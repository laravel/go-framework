package slack

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/notification"
)

// A Route is where a notifiable receives Slack messages: a channel that a
// bot token posts to, or an incoming webhook.
//
//	slack.Route{Channel: "C0123ABCDEF"}
//	slack.Route{Channel: "C0123ABCDEF", Token: installation.BotToken}
//	slack.Route{Webhook: "https://hooks.slack.com/services/T0/B0/XXXX"}
//
// The zero Route receives no messages. Its String never shows the token
// or the webhook's URL.
type Route struct {
	// Channel is a channel ID, as in C0123ABCDEF, a user ID for a direct
	// message from the app, or a name, as in #ops. Slack recommends IDs,
	// which survive renames. chat.postMessage posts to it.
	Channel string `json:"channel,omitzero"`
	// Token is the bot token that posts to Channel, such as the token of a
	// workspace that installed your app. Empty means SLACK_BOT_TOKEN.
	Token string `json:"token,omitzero"`
	// Webhook is an incoming webhook's URL, which posts to the channel
	// chosen when the webhook was made, with no token. A route has a
	// Channel or a Webhook, not both.
	Webhook string `json:"webhook,omitzero"`
}

// String describes the route without its secrets.
func (r Route) String() string {
	switch {
	case r.Webhook != "":
		return "webhook [redacted]"
	case r.Token != "":
		return r.Channel + " with token [redacted]"
	}

	return r.Channel
}

// A Notifiable receives Slack notifications at a route. A zero route skips
// the channel for that notifiable.
type Notifiable interface {
	SlackRoute() Route
}

// Channel posts notifications' [Message] values to the notifiable's
// [Notifiable.SlackRoute]. Laravel registers it, so a notification posts to
// Slack by adding a Message to its Channels.
var Channel = notification.NewChannel("slack", Notifiable.SlackRoute, func(ctx context.Context, route Route, message Message) error {
	return from(ctx, "slack.Channel").post(ctx, route, message)
})

// post checks the message and posts it to route, or records it.
func (b *Bot) post(ctx context.Context, route Route, message Message) error {
	if err := message.Validate(); err != nil {
		return err
	}
	if route.Webhook != "" && route.Channel != "" {
		return errors.New("slack: the route has a channel and a webhook: give it one")
	}
	if recorder, ok := b.recorder.Get(); ok {
		recorder.Record(Post{Route: route, Message: message})
		return nil
	}
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}

	switch {
	case route.Webhook != "":
		err = postWebhook(ctx, route.Webhook, body)
	default:
		err = postMessage(ctx, route, body)
	}
	if err == nil {
		b.logger.DebugContext(ctx, "Slack message posted", "route", route.String())
	}

	return err
}

// postMessage posts with chat.postMessage.
func postMessage(ctx context.Context, route Route, body []byte) error {
	cfg := config.From(ctx).Slack
	token := cmp.Or(route.Token, cfg.BotToken)
	if token == "" {
		return errors.New("slack: the route has no bot token: set SLACK_BOT_TOKEN or give the route a Token")
	}
	body = append([]byte(`{"channel":`+strconv.Quote(route.Channel)+","), body[1:]...)

	res, err := client(cfg).Token(token).Body(body, "application/json; charset=utf-8").Post(ctx, "https://slack.com/api/chat.postMessage")
	if err != nil {
		return fmt.Errorf("slack: couldn't send the message to Slack: %w", err)
	}
	if !res.Successful() {
		return &RejectedError{Status: res.Status, Err: fmt.Errorf("slack: Slack refused the message with HTTP %d", res.Status)}
	}
	var reply struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := res.JSON(&reply); err != nil {
		return fmt.Errorf("slack: Slack's answer doesn't decode: %w", err)
	}
	if !reply.OK {
		return &RejectedError{Status: res.Status, Code: reply.Error, Err: fmt.Errorf("slack: Slack refused the message: %s", reply.Error)}
	}

	return nil
}

// postWebhook posts to a webhook, whose URL is its secret, so no error
// holds the HTTP client's error, which names the URL.
func postWebhook(ctx context.Context, url string, body []byte) error {
	res, err := client(config.From(ctx).Slack).Body(body, "application/json; charset=utf-8").Post(ctx, url)
	if err != nil {
		return errors.New("slack: couldn't send the message to Slack's webhook: no response arrived")
	}
	if !res.Successful() {
		return &RejectedError{Status: res.Status, Err: fmt.Errorf("slack: Slack's webhook refused the message with HTTP %d: %s", res.Status, res.Text())}
	}

	return nil
}

// client returns the application's HTTP client with the Slack timeout.
func client(cfg config.Slack) *httpclient.Client {
	return httpclient.Timeout(cmp.Or(cfg.Timeout, 10*time.Second))
}

// A RejectedError is Slack's refusal of a request, such as a message or an
// installation.
type RejectedError struct {
	// Status is the HTTP status Slack answered.
	Status int
	// Code is Slack's error in an answer with ok: false, such as
	// channel_not_found, or empty for an HTTP error.
	Code string
	Err  error
}

func (e *RejectedError) Error() string {
	return e.Err.Error()
}

func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether posting again can't succeed, so a queued
// notification fails without another try: any error code other than a
// rate limit or an outage at Slack, and a 4xx status other than 408, 409,
// and 429.
func (e *RejectedError) Permanent() bool {
	if e.Code != "" {
		switch e.Code {
		case "ratelimited", "rate_limited", "internal_error", "fatal_error", "service_unavailable", "request_timeout":
			return false
		}

		return true
	}

	return httpclient.PermanentStatus(e.Status)
}
