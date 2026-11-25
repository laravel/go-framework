// Package mailtest records the email an application sends, so a test can
// assert on it without reaching a provider. Install a [Fake] on the test's
// client with [New]:
//
//	func TestShippingEmailsTheCustomer(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		sent := mailtest.New(client)
//
//		client.Post("/orders/1/ship", nil).AssertRedirect("/orders/1")
//
//		sent.AssertSent(func(m mails.OrderShipped, email *mail.Email) bool {
//			return email.HasTo("taylor@laravel.com")
//		})
//	}
//
// The fake records the rendered email, so a view that fails to render
// fails the send, and assertions can read the HTML and text bodies.
package mailtest

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/mail"
)

// A Fake is a mail transport that records each email in place of sending
// it. It's safe for concurrent use.
type Fake struct {
	t testing.TB

	mu     sync.Mutex
	emails []*mail.Email
	queued []mail.QueuedEmail
}

// New returns a fake that fails t when an assertion fails.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{}
	f.t = fake.Install(client, "mailtest.New", "keep the fake that call returned, and assert on it", func(app interface{ Mailer() *mail.Mailer }) bool {
		return app.Mailer().Fake(f)
	})

	return f
}

// Send records the email.
func (f *Fake) Send(_ context.Context, email *mail.Email) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emails = append(f.emails, email)

	return nil
}

// RecordQueued records an email that [mail.Mailer.Queue] would have
// queued, in place of queueing it. Inside a transaction, that is once it
// commits.
func (f *Fake) RecordQueued(_ context.Context, email mail.QueuedEmail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queued = append(f.queued, email)

	return nil
}

// QueuedEmails returns every email the fake recorded as queued, in the
// order they were queued.
func (f *Fake) QueuedEmails() []mail.QueuedEmail {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]mail.QueuedEmail(nil), f.queued...)
}

// Emails returns every email the fake recorded, in the order they were
// sent.
func (f *Fake) Emails() []*mail.Email {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]*mail.Email(nil), f.emails...)
}

// AssertNothingSent fails the test when any email was sent or queued.
func (f *Fake) AssertNothingSent() {
	f.t.Helper()
	if emails := f.Emails(); len(emails) > 0 {
		f.t.Errorf("mailtest: expected no email, but %d were sent:\n%s", len(emails), describe(emails))
	}
	if queued := f.QueuedEmails(); len(queued) > 0 {
		f.t.Errorf("mailtest: expected no email, but %d were queued:\n%s", len(queued), describeQueued(queued))
	}
}

// Sent returns the mailables of type M that were sent, and the emails
// rendered from them, in the order they were sent.
func (f *Fake) Sent[M mail.Mailable]() []Email[M] {
	var sent []Email[M]
	for _, email := range f.Emails() {
		if mailable, ok := email.Mailable.(M); ok {
			sent = append(sent, Email[M]{Mailable: mailable, Email: email})
		}
	}

	return sent
}

// An Email is a mailable of type M that was sent, and the email rendered
// from it.
type Email[M mail.Mailable] struct {
	Mailable M
	*mail.Email
}

// AssertSent fails the test unless a mailable of type M was sent. With a
// match function, one of them must also match:
//
//	fake.AssertSent[mails.Welcome]()
//	fake.AssertSent(func(m mails.OrderShipped, email *mail.Email) bool {
//		return m.Order.ID == order.ID && email.HasTo("taylor@laravel.com")
//	})
func (f *Fake) AssertSent[M mail.Mailable](match ...func(M, *mail.Email) bool) {
	f.t.Helper()
	for _, sent := range f.Sent[M]() {
		if len(match) == 0 || match[0](sent.Mailable, sent.Email) {
			return
		}
	}

	what := "a"
	if len(match) > 0 {
		what = "a matching"
	}
	f.t.Errorf("mailtest: expected %s %s to be sent, but none was. Sent:\n%s", what, typeName[M](), describe(f.Emails()))
}

// AssertSentTimes fails the test unless exactly count mailables of type M
// were sent.
func (f *Fake) AssertSentTimes[M mail.Mailable](count int) {
	f.t.Helper()
	if sent := len(f.Sent[M]()); sent != count {
		f.t.Errorf("mailtest: expected %s to be sent %d times, but it was sent %d times. Sent:\n%s", typeName[M](), count, sent, describe(f.Emails()))
	}
}

// AssertNotSent fails the test when a mailable of type M was sent or
// queued.
func (f *Fake) AssertNotSent[M mail.Mailable]() {
	f.t.Helper()
	if sent := len(f.Sent[M]()); sent > 0 {
		f.t.Errorf("mailtest: expected no %s to be sent, but %d were", typeName[M](), sent)
	}
	if queued := len(f.Queued[M]()); queued > 0 {
		f.t.Errorf("mailtest: expected no %s to be sent, but %d were queued", typeName[M](), queued)
	}
}

// Queued returns the mailables of type M that were queued, and where each
// went, in the order they were queued.
func (f *Fake) Queued[M mail.Mailable]() []QueuedEmail[M] {
	var queued []QueuedEmail[M]
	for _, email := range f.QueuedEmails() {
		if mailable, ok := email.Mailable.(M); ok {
			queued = append(queued, QueuedEmail[M]{Mailable: mailable, QueuedEmail: email})
		}
	}

	return queued
}

// A QueuedEmail is a mailable of type M that was queued, the email
// rendered from it, and where it went.
type QueuedEmail[M mail.Mailable] struct {
	Mailable M
	mail.QueuedEmail
}

// AssertQueued fails the test unless a mailable of type M was queued. With
// a match function, one of them must also match:
//
//	fake.AssertQueued(func(m mails.OrderShipped, email mail.QueuedEmail) bool {
//		return email.HasTo("taylor@laravel.com") && email.Queue == "mail"
//	})
func (f *Fake) AssertQueued[M mail.Mailable](match ...func(M, mail.QueuedEmail) bool) {
	f.t.Helper()
	for _, queued := range f.Queued[M]() {
		if len(match) == 0 || match[0](queued.Mailable, queued.QueuedEmail) {
			return
		}
	}

	what := "a"
	if len(match) > 0 {
		what = "a matching"
	}
	f.t.Errorf("mailtest: expected %s %s to be queued, but none was. Queued:\n%s", what, typeName[M](), describeQueued(f.QueuedEmails()))
}

// AssertQueuedTimes fails the test unless exactly count mailables of type
// M were queued.
func (f *Fake) AssertQueuedTimes[M mail.Mailable](count int) {
	f.t.Helper()
	if queued := len(f.Queued[M]()); queued != count {
		f.t.Errorf("mailtest: expected %s to be queued %d times, but it was queued %d times. Queued:\n%s", typeName[M](), count, queued, describeQueued(f.QueuedEmails()))
	}
}

func typeName[M any]() string {
	return reflect.TypeFor[M]().String()
}

func describe(emails []*mail.Email) string {
	if len(emails) == 0 {
		return "  (nothing)"
	}

	var lines []string
	for _, email := range emails {
		var to []string
		for _, address := range email.To {
			to = append(to, address.Email)
		}
		lines = append(lines, fmt.Sprintf("  %T to %s: %q", email.Mailable, strings.Join(to, ", "), email.Subject))
	}

	return strings.Join(lines, "\n")
}

func describeQueued(queued []mail.QueuedEmail) string {
	emails := make([]*mail.Email, len(queued))
	for i, email := range queued {
		emails[i] = email.Email
	}

	return describe(emails)
}
