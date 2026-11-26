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

	"go.laravel.com/httpclient"
)

// Reverb publishes broadcasts to a [Laravel Reverb] server, or any server that
// implements the Pusher HTTP API, and signs subscription grants for private
// and presence channels.
//
// [Laravel Reverb]: https://reverb.laravel.com
type Reverb struct {
	// AppID is the application's ID, containing only ASCII letters, digits,
	// underscores, and hyphens.
	AppID string
	// Key is the public application key shared with browser clients.
	Key string
	// Secret signs API requests and channel grants. Keep it on the server.
	Secret string
	// URL is the server's HTTP or HTTPS origin without a path, such as
	// "http://localhost:8080".
	URL string
	// Timeout caps how long each HTTP request to the server may take. Zero
	// defaults to 10 seconds.
	Timeout time.Duration
	// Client sends the HTTP requests. Nil uses [http.DefaultClient].
	Client *http.Client
}

// Validate checks that the connection's AppID, Key, Secret, and URL are
// configured and well-formed, returning an error if any field is invalid.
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

// Publish sends message to the Reverb server in batches of up to 100 channels.
// If a later batch fails, earlier batches have already been published.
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

// RejectedError reports that the broadcast server rejected a publish request
// with a non-2xx HTTP status, such as 401 for an invalid REVERB_APP_SECRET.
type RejectedError struct {
	// Status is the HTTP status code returned by the server.
	Status int
	// Err describes the rejection and includes any response body snippet.
	Err error
}

// Error returns the rejection message.
func (e *RejectedError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying rejection error.
func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether retrying the publish cannot succeed, which is true
// for 4xx responses other than 408, 409, and 429. Queued broadcast jobs stop
// retrying when Permanent returns true.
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

// Log is a [Connection] that writes each broadcast to Logger at the info level
// without sending it over the network. It records the event name, channels,
// payload, and excluded socket ID, making it useful during local development.
type Log struct {
	// Logger receives logged broadcasts. Nil uses [slog.Default].
	Logger *slog.Logger
}

// Publish logs message at the info level and returns nil.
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

// Discard is a [Connection] that drops every broadcast without publishing or
// logging it.
type Discard struct{}

// Publish discards the message and returns nil.
func (Discard) Publish(context.Context, Message) error {
	return nil
}
