package sms

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"go.laravel.com/httpclient"
)

// Message is a validated SMS ready for a [Sender] to deliver, with its
// recipient normalized to E.164 form.
type Message struct {
	// ID is a time-ordered UUID preserved across retries of a queued message.
	// The [Telnyx] sender passes it as the HTTP Idempotency-Key header.
	ID string `json:"id"`
	// From is the sending number, short code, or alphanumeric sender ID. It
	// falls back from the message to the sender's setting, then SMS_FROM, or
	// stays empty when the provider chooses one (such as a Telnyx messaging
	// profile).
	From string `json:"from,omitempty"`
	// To is the recipient phone number in E.164 form, such as "+15555550123".
	To string `json:"to"`
	// Text is the message body.
	Text string `json:"text"`
}

// Normalize formats number in E.164 form by stripping spaces, hyphens, dots,
// and parentheses, turning "+1 (555) 555-0123" into "+15555550123".
//
// Normalize returns an error if the number lacks a leading "+" and country
// code, or if the "+" is not followed by 7 to 15 digits starting with a
// non-zero digit.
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

// RejectedError reports that an SMS provider refused a message with a non-2xx
// HTTP status.
type RejectedError struct {
	// Provider names the provider, such as Telnyx, for the span that sent
	// the message.
	Provider string
	// Status is the HTTP status code returned by the provider.
	Status int
	// Err describes the provider's rejection.
	Err error
	// InProgress reports whether a 409 response indicates that a prior request
	// with the same idempotency key is still running, in which case retrying
	// may succeed.
	InProgress bool
}

// Error returns the rejection message.
func (e *RejectedError) Error() string {
	return e.Err.Error()
}

// TraceSummary describes the rejection by its provider and status, never
// the provider's message, which may repeat a phone number.
func (e *RejectedError) TraceSummary() (string, string) {
	provider := e.Provider
	if provider == "" {
		provider = "the provider"
	}

	return strconv.Itoa(e.Status), fmt.Sprintf("%s rejected the message with HTTP %d", provider, e.Status)
}

// Unwrap returns the underlying rejection error.
func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether retrying cannot succeed. It returns true for 4xx
// statuses other than 408, 429, and 409 responses where InProgress is true.
// Queued SMS jobs stop retrying when Permanent returns true.
func (e *RejectedError) Permanent() bool {
	if e.Status == 409 {
		return !e.InProgress
	}

	return httpclient.PermanentStatus(e.Status)
}
