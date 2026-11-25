// Package smstest records the text messages an application sends, so a
// test can assert on them without texting a real phone. Install a [Fake] on
// the test's client with [New]:
//
//	func TestShippingTextsTheCustomer(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		texts := smstest.New(client)
//
//		client.Post("/orders/1/ship", nil).AssertRedirect("/orders/1")
//
//		texts.AssertSent(func(message sms.Message) bool {
//			return message.To == "+15555550123" && strings.Contains(message.Text, "has shipped")
//		})
//	}
//
// The fake records each checked message, so an invalid number or an empty
// text fails the send as it would in production.
package smstest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/sms"
)

// A Fake is a sender that records each message in place of sending it.
// It's safe for concurrent use.
type Fake struct {
	t testing.TB

	mu     sync.Mutex
	sent   []sms.Message
	queued []sms.QueuedMessage
}

// New returns a fake that fails t when an assertion fails.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{}
	f.t = fake.Install(client, "smstest.New", "keep the fake that call returned, and assert on it", func(app interface{ SMS() *sms.Texter }) bool {
		return app.SMS().Fake(f)
	})

	return f
}

// Send records the message.
func (f *Fake) Send(_ context.Context, message sms.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, message)

	return nil
}

// RecordQueued records a message that [sms.Texter.Queue] would have
// queued, in place of queueing it. Inside a transaction, that is once it
// commits.
func (f *Fake) RecordQueued(_ context.Context, message sms.QueuedMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queued = append(f.queued, message)

	return nil
}

// Sent returns the messages sent with Send, in order.
func (f *Fake) Sent() []sms.Message {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]sms.Message(nil), f.sent...)
}

// Queued returns the messages queued with Queue, in order, with where each
// would have gone.
func (f *Fake) Queued() []sms.QueuedMessage {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]sms.QueuedMessage(nil), f.queued...)
}

// AssertSent fails the test unless a sent message matches match.
func (f *Fake) AssertSent(match func(message sms.Message) bool) {
	f.t.Helper()
	for _, message := range f.Sent() {
		if match(message) {
			return
		}
	}
	f.t.Errorf("smstest: expected a matching text message to be sent, but none was. Recorded:\n%s", f.describe())
}

// AssertSentTimes fails the test unless exactly count messages were sent.
func (f *Fake) AssertSentTimes(count int) {
	f.t.Helper()
	if sent := len(f.Sent()); sent != count {
		f.t.Errorf("smstest: expected %d text messages to be sent, but %d were. Recorded:\n%s", count, sent, f.describe())
	}
}

// AssertQueued fails the test unless a queued message matches match, which
// reads where the message would have gone too:
//
//	texts.AssertQueued(func(message sms.QueuedMessage) bool {
//		return message.Queue == "sms" && message.Delay == 5*time.Minute
//	})
func (f *Fake) AssertQueued(match func(message sms.QueuedMessage) bool) {
	f.t.Helper()
	for _, message := range f.Queued() {
		if match(message) {
			return
		}
	}
	f.t.Errorf("smstest: expected a matching text message to be queued, but none was. Recorded:\n%s", f.describe())
}

// AssertQueuedTimes fails the test unless exactly count messages were
// queued.
func (f *Fake) AssertQueuedTimes(count int) {
	f.t.Helper()
	if queued := len(f.Queued()); queued != count {
		f.t.Errorf("smstest: expected %d text messages to be queued, but %d were. Recorded:\n%s", count, queued, f.describe())
	}
}

// AssertNothingSent fails the test when any message was sent or queued.
func (f *Fake) AssertNothingSent() {
	f.t.Helper()
	if len(f.Sent())+len(f.Queued()) > 0 {
		f.t.Errorf("smstest: expected no text message, but some were recorded:\n%s", f.describe())
	}
}

func (f *Fake) describe() string {
	var lines []string
	for _, message := range f.Sent() {
		lines = append(lines, fmt.Sprintf("  sent to %s: %q", message.To, message.Text))
	}
	for _, message := range f.Queued() {
		lines = append(lines, fmt.Sprintf("  queued via %s to %s: %q", message.Sender, message.To, message.Text))
	}
	if len(lines) == 0 {
		return "  (nothing)"
	}

	return strings.Join(lines, "\n")
}
