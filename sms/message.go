package sms

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"go.laravel.com/httpclient"
)

// A Message is a text message as a sender receives it: checked, with its
// recipient in E.164 form.
type Message struct {
	// ID is a time-ordered UUID that stays the same across a queued
	// message's retries. The telnyx sender sends it as the request's
	// idempotency key.
	ID string `json:"id"`
	// From is the number or sender ID the message comes from: the
	// message's own, the sender's, SMS_FROM, or empty for a sender that
	// picks one itself, such as a Telnyx messaging profile.
	From string `json:"from,omitempty"`
	// To is the recipient, in E.164 form, such as +15555550123.
	To string `json:"to"`
	// Text is the message's text.
	Text string `json:"text"`
}

// Normalize returns number in E.164 form, with spaces, dashes, dots, and
// parentheses removed, so +1 (555) 555-0123 becomes +15555550123. It
// fails when the number has no leading + and country code, since a
// national number such as 555-0123 could be in any country, or when the +
// isn't followed by 7 to 15 digits whose first isn't 0.
func Normalize(number string) (string, error) {
	normalized := strings.Map(func(r rune) rune {
		if strings.ContainsRune(" -.()", r) {
			return -1
		}

		return r
	}, number)
	digits, ok := strings.CutPrefix(normalized, "+")
	valid := ok && len(digits) >= 7 && len(digits) <= 15 && digits[0] != '0' && strings.Trim(digits, "0123456789") == ""
	if !valid {
		return "", fmt.Errorf("sms: the phone number %q must be in E.164 form, such as +15555550123", number)
	}

	return normalized, nil
}

// check returns the message with its recipient in E.164 form, or an error
// that names what's wrong with it.
func check(message Message) (Message, error) {
	to, err := Normalize(message.To)
	if err != nil {
		return Message{}, err
	}
	message.To = to
	if message.Text == "" {
		return Message{}, errors.New("sms: the message has no text")
	}
	if message.From != "" && strings.ContainsFunc(message.From, unicode.IsControl) {
		return Message{}, fmt.Errorf("sms: the sender %q must be a number or a sender ID", message.From)
	}

	return message, nil
}

// A RejectedError is a provider's refusal of a message, with the HTTP
// status it answered.
type RejectedError struct {
	Status int
	Err    error
	// InProgress reports a 409 that says a request with the same
	// idempotency key is still running, which a retry can wait out.
	InProgress bool
}

func (e *RejectedError) Error() string {
	return e.Err.Error()
}

func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether sending again can't succeed: a 4xx status
// other than 408 and 429, and other than a 409 for a request still in
// progress. A queued message fails without another try.
func (e *RejectedError) Permanent() bool {
	if e.Status == 409 {
		return !e.InProgress
	}

	return httpclient.PermanentStatus(e.Status)
}
