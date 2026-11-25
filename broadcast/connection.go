package broadcast

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/laravel/go-framework/httpclient"
)

// Reverb publishes to a [Reverb] server, or another server that speaks the
// Pusher HTTP API, and signs the grants that let browsers subscribe to its
// private and presence channels.
//
// [Reverb]: https://reverb.laravel.com
type Reverb struct {
	// AppID is the application's ID, which holds ASCII letters, digits,
	// underscores, and hyphens.
	AppID string
	// Key is the application's key, which the browser also has.
	Key string
	// Secret signs requests and grants. Keep it on the server.
	Secret string
	// URL is the server's HTTP or HTTPS origin, such as
	// http://localhost:8080, without a path.
	URL string
	// Timeout is how long each request to the server may take. Zero means
	// ten seconds.
	Timeout time.Duration
	// Client sends the requests. Nil means [http.DefaultClient].
	Client *http.Client
}

// Validate reports whether the connection's settings can work.
func (r *Reverb) Validate() error {
	if r.AppID == "" || strings.ContainsFunc(r.AppID, func(c rune) bool { return !isAlphanumeric(c) && c != '_' && c != '-' }) {
		return errors.New("broadcast: Reverb needs an application ID of ASCII letters, digits, underscores, or hyphens: set REVERB_APP_ID")
	}
	if r.Key == "" || r.Secret == "" {
		return errors.New("broadcast: Reverb needs the application's key and secret: set REVERB_APP_KEY and REVERB_APP_SECRET")
	}
	origin, err := url.Parse(r.URL)
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.User != nil || strings.Trim(origin.Path, "/") != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return errors.New("broadcast: Reverb's URL must be an HTTP or HTTPS origin, such as http://localhost:8080: check REVERB_SCHEME, REVERB_HOST, and REVERB_PORT")
	}

	return nil
}

// Publish sends the message to the server, 100 channels at a time, as the
// API allows. When a later request fails, the earlier channels have the
// message already.
func (r *Reverb) Publish(ctx context.Context, message Message) error {
	if err := r.Validate(); err != nil {
		return err
	}
	path := "/apps/" + r.AppID + "/events"
	endpoint := strings.TrimRight(r.URL, "/") + path

	for chunk := range slices.Chunk(message.Channels, 100) {
		names := make([]string, len(chunk))
		for i, channel := range chunk {
			names[i] = channel.String()
		}
		body, err := json.Marshal(event{Name: message.Name, Channels: names, Data: string(message.Data), SocketID: message.Socket})
		if err != nil {
			return err
		}
		if err := r.post(ctx, endpoint+"?"+r.signedQuery(path, body, time.Now().Unix()), body); err != nil {
			return err
		}
	}

	return nil
}

// event is the body of a request to publish an event.
type event struct {
	Name     string   `json:"name"`
	Channels []string `json:"channels"`
	Data     string   `json:"data"`
	SocketID string   `json:"socket_id,omitzero"`
}

func (r *Reverb) post(ctx context.Context, endpoint string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.Timeout, 10*time.Second))
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("broadcast: Reverb's URL is invalid: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := cmp.Or(r.Client, http.DefaultClient).Do(req)
	if err != nil {
		// The URL carries the request's signature, so the error leaves it out.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return fmt.Errorf("broadcast: publishing to Reverb failed: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode < 200 || res.StatusCode > 299 {
		reason := fmt.Sprintf("broadcast: Reverb refused the broadcast with HTTP %d", res.StatusCode)
		body, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		if body := strings.TrimSpace(string(body)); body != "" {
			reason += ": " + body
		}
		return &RejectedError{Status: res.StatusCode, Err: errors.New(reason)}
	}

	return nil
}

// A RejectedError is the server's refusal of a broadcast, with the HTTP
// status it answered and the reason it gave, such as a 401 for a wrong
// REVERB_APP_SECRET.
type RejectedError struct {
	Status int
	Err    error
}

func (e *RejectedError) Error() string {
	return e.Err.Error()
}

func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether publishing again can't succeed: a 4xx status
// other than 408, 409, and 429. A queued broadcast fails without another
// try.
func (e *RejectedError) Permanent() bool {
	return httpclient.PermanentStatus(e.Status)
}

// signedQuery returns the query string that authenticates a request to
// path with body, as the Pusher HTTP API describes.
func (r *Reverb) signedQuery(path string, body []byte, timestamp int64) string {
	digest := md5.Sum(body)
	query := "auth_key=" + url.QueryEscape(r.Key) +
		"&auth_timestamp=" + strconv.FormatInt(timestamp, 10) +
		"&auth_version=1.0" +
		"&body_md5=" + hex.EncodeToString(digest[:])

	return query + "&auth_signature=" + r.sign("POST\n"+path+"\n"+query)
}

func (r *Reverb) grant(socket, channel, channelData string) (Grant, error) {
	if err := r.Validate(); err != nil {
		return Grant{}, err
	}
	signed := socket + ":" + channel
	if channelData != "" {
		signed += ":" + channelData
	}

	return Grant{Auth: r.Key + ":" + r.sign(signed), ChannelData: channelData}, nil
}

func (r *Reverb) sign(message string) string {
	mac := hmac.New(sha256.New, []byte(r.Secret))
	mac.Write([]byte(message))

	return hex.EncodeToString(mac.Sum(nil))
}

// Log writes each message to its logger at the info level, with its event
// name, channels, payload, and the socket it leaves out, and publishes
// nothing. It suits local development.
type Log struct {
	Logger *slog.Logger
}

// Publish logs the message.
func (l Log) Publish(ctx context.Context, message Message) error {
	names := make([]string, len(message.Channels))
	for i, channel := range message.Channels {
		names[i] = channel.String()
	}
	attrs := []any{"event", message.Name, "channels", strings.Join(names, ", "), "payload", string(message.Data)}
	if message.Socket != "" {
		attrs = append(attrs, "socket_id", message.Socket)
	}
	cmp.Or(l.Logger, slog.Default()).InfoContext(ctx, "broadcasting event", attrs...)

	return nil
}

// Discard publishes nothing and logs nothing.
type Discard struct{}

// Publish does nothing.
func (Discard) Publish(context.Context, Message) error {
	return nil
}
