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
)

// LogSender sends messages nowhere. It logs each message's ID, sender, and
// recipient at the info level, and its text at debug, so a sign-in code
// stays out of logs unless LOG_LEVEL is debug. It's the default sender, for
// local development.
type LogSender struct {
	// Logger receives the lines. Nil means [slog.Default].
	Logger *slog.Logger
}

// Send logs the message.
func (s LogSender) Send(ctx context.Context, message Message) error {
	logger := cmp.Or(s.Logger, slog.Default())
	logger.InfoContext(ctx, "SMS logged", "id", message.ID, "from", message.From, "to", message.To)
	logger.DebugContext(ctx, "SMS logged text", "id", message.ID, "text", message.Text)

	return nil
}

// Telnyx sends messages with Telnyx's POST /v2/messages, through the
// HTTP client of the application that each send's ctx carries, so
// httpclienttest fakes it in tests.
//
// Each request sends the API key as a bearer token and the message's ID as
// its Idempotency-Key, so when a retry repeats a request that Telnyx
// already accepted, Telnyx returns its first response in place of sending
// the message again.
type Telnyx struct {
	Settings config.Telnyx
}

// Send sends the message. A refusal is a [*RejectedError].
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

	return nil
}

// rejection is Telnyx's refusal, with the detail of its first error.
func rejection(res *httpclient.Response) error {
	var answer struct {
		Errors []struct {
			Code   string `json:"code"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	reason := strings.TrimSpace(res.Text())
	inProgress := false
	if res.JSON(&answer) == nil && len(answer.Errors) > 0 {
		reason = cmp.Or(answer.Errors[0].Detail, answer.Errors[0].Title, reason)
		for _, e := range answer.Errors {
			inProgress = inProgress || e.Code == "10036"
		}
	}

	return &RejectedError{
		Status:     res.Status,
		Err:        fmt.Errorf("sms: Telnyx rejected the message with HTTP %d: %s", res.Status, reason),
		InProgress: res.Status == 409 && inProgress,
	}
}
