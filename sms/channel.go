package sms

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"go.laravel.com/notification"
	"go.laravel.com/queue"
)

// A Notifiable receives text message notifications at a phone number in
// E.164 form. An empty number skips the channel for that notifiable.
type Notifiable interface {
	SMSNumber() string
}

// Text is a notification's text message, which the [Channel] sends to the
// notifiable's [Notifiable.SMSNumber]:
//
//	return notification.Messages{
//		Channels: []any{sms.Text{Body: fmt.Sprintf("Invoice #%d is paid.", n.Invoice.ID)}},
//	}, nil
type Text struct {
	// Body is the message's text.
	Body string `json:"body"`
	// From is the number, short code, or sender ID the message comes from,
	// in place of the sender's number and SMS_FROM.
	From string `json:"from,omitzero"`
	// Sender names the sender that sends the text, such as "alerts", in
	// place of SMS_SENDER, as [Use] does. Sending panics when the
	// application has no sender with the name.
	Sender string `json:"sender,omitzero"`
	// ID is the provider's idempotency key. Empty means a new key for each
	// send. A queued notification keeps the key it was queued with, so its
	// retries don't text the notifiable twice.
	ID string `json:"id,omitzero"`
}

// Validate checks the text as the notification builds it, so an empty
// body fails before anything is sent.
func (t Text) Validate() error {
	if t.Body == "" {
		return errors.New("sms: the message has no text")
	}
	if strings.ContainsFunc(t.From, unicode.IsControl) {
		return fmt.Errorf("sms: the sender %q must be a number or a sender ID", t.From)
	}

	return nil
}

// MarshalJSON encodes the text for a queued notification, with an ID that
// its retries share.
func (t Text) MarshalJSON() ([]byte, error) {
	type plain Text
	if t.ID == "" {
		t.ID = queue.NewID()
	}

	return json.Marshal(plain(t))
}

// Channel sends notifications' [Text] messages through the application's
// default sender, or the one the text names. Laravel registers it, so a
// notification sends a text message by adding a Text to its Channels.
var Channel = notification.NewChannel("sms", Notifiable.SMSNumber, func(ctx context.Context, number string, text Text) error {
	t := To(number)
	if text.Sender != "" {
		t = t.Use(text.Sender)
	}
	t = t.bind(ctx, "sms.Channel")
	if text.From != "" {
		t = t.From(text.From)
	}

	return t.send(ctx, text.ID, text.Body)
})
