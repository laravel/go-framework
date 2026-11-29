package sms

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/internal/telemetry"
)

// LogSender is a [Sender] that logs messages instead of sending them over the
// network. It logs the message ID, sender, and recipient at the info level and
// the message body at the debug level, keeping sensitive values such as sign-in
// codes out of logs unless LOG_LEVEL is debug. LogSender is the default sender
// for local development.
type LogSender struct {
	// Logger receives logged messages. Nil uses [slog.Default].
	Logger *slog.Logger
}

// Send writes message to Logger and returns nil.
func (s LogSender) Send(ctx context.Context, message Message) error {
	logger := cmp.Or(s.Logger, slog.Default())
	// The preview shows the message's numbers and text, so it reaches the
	// application's logs but isn't a span event.
	ctx = telemetry.LocalOnly(ctx)
	logger.InfoContext(ctx, "SMS logged", "id", message.ID, "from", message.From, "to", message.To)
	logger.DebugContext(ctx, "SMS logged text", "id", message.ID, "text", message.Text)

	return nil
}

// Telnyx is a [Sender] that delivers SMS messages through Telnyx's
// POST /v2/messages endpoint using the application's HTTP client from ctx, so
// httpclienttest can intercept requests in tests.
//
// Each request authenticates with Settings.Key as a bearer token and sends
// message.ID as the Idempotency-Key header so retries do not deliver duplicate
// messages.
type Telnyx struct {
	// Settings configures the Telnyx API key, endpoint, messaging profile, and
	// timeout.
	Settings config.Telnyx
}

// Send delivers message through Telnyx. It returns an error if the API key or
// sender configuration is missing or if the HTTP request fails, and returns a
// [*RejectedError] when Telnyx responds with a non-2xx status.
func (t Telnyx) Send(ctx context.Context, message Message) error {
	if t.Settings.Key == "" {
		return errors.New("sms: the Telnyx sender has no API key: set TELNYX_KEY or TELNYX_API_KEY")
	}
	body := map[string]string{"to": message.To, "text": message.Text}
	if message.From != "" {
		body["from"] = message.From
	}
	if t.Settings.MessagingProfileID != "" {
		body["messaging_profile_id"] = t.Settings.MessagingProfileID
	} else if message.From == "" {
		return errors.New("sms: the Telnyx sender needs a number to send from or a messaging profile: set SMS_FROM or TELNYX_MESSAGING_PROFILE_ID")
	}

	endpoint := strings.TrimRight(cmp.Or(t.Settings.Endpoint, "https://api.telnyx.com"), "/")
	res, err := httpclient.Token(t.Settings.Key).
		Header("Idempotency-Key", message.ID).
		Timeout(cmp.Or(t.Settings.Timeout, 10*time.Second)).
		JSON(body).
		Post(ctx, endpoint+"/v2/messages")
	if err != nil {
		return fmt.Errorf("sms: couldn't send the message to Telnyx: %w", err)
	}
	if !res.Successful() {
		return rejection(res)
	}
	type sent struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if created, err := res.JSON[sent](); err == nil {
		telemetry.SetProviderMessageID(ctx, "sms.provider.message_id", created.Data.ID)
	}

	return nil
}

// rejection is Telnyx's refusal, with the detail of its first error.
func rejection(res *httpclient.Response) error {
	type errorResponse struct {
		Errors []struct {
			Code   string `json:"code"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	reason := strings.TrimSpace(res.Text())
	inProgress := false
	if answer, err := res.JSON[errorResponse](); err == nil && len(answer.Errors) > 0 {
		reason = cmp.Or(answer.Errors[0].Detail, answer.Errors[0].Title, reason)
		for _, e := range answer.Errors {
			inProgress = inProgress || e.Code == "10036"
		}
	}

	return &RejectedError{
		Provider:   "Telnyx",
		Status:     res.Status,
		Err:        fmt.Errorf("sms: Telnyx rejected the message with HTTP %d: %s", res.Status, reason),
		InProgress: res.Status == 409 && inProgress,
	}
}
