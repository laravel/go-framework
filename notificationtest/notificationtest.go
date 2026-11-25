// Package notificationtest records notifications in tests, in place of
// sending them, and asserts what was sent.
//
// Install a [Fake] on the test's client with [New]:
//
//	func TestPayingAnInvoiceNotifiesTheCustomer(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase)
//		sent := notificationtest.New(client)
//
//		client.Post("/invoices/1/pay", nil).AssertRedirect("/invoices/1")
//
//		sent.AssertSentTo[notifications.InvoicePaid](user)
//	}
//
// The fake still builds, renders, and validates every message, so a
// template error fails the test as it would fail a real send.
package notificationtest

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/mail"
	"go.laravel.com/notification"
)

// A Fake records notifications for one test. It is a
// [notification.Recorder], and requests may record at the same time.
type Fake struct {
	t    testing.TB
	mu   sync.Mutex
	sent []notification.Sent
}

// New returns a fake that fails t when an assertion fails.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{}
	f.t = fake.Install(client, "notificationtest.New", "keep the fake that call returned, and assert on it", func(app interface{ Notifier() *notification.Notifier }) bool {
		return app.Notifier().Fake(f)
	})

	return f
}

// Record keeps one notifiable's messages.
func (f *Fake) Record(sent notification.Sent) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sent = append(f.sent, sent)
}

// Sent is a notification of type T as one notifiable received it.
type Sent[T any] struct {
	// Notification is the notification.
	Notification T
	// Notifiable is the notifiable that received it.
	Notifiable any
	// Mail is the rendered email, or nil when the notifiable received no
	// email.
	Mail *mail.Email
	// Messages are the messages on package channels, in order. [Message]
	// finds one by its type.
	Messages []any
	// Queued reports whether the notification was queued, with
	// Notifier.Queue, rather than sent.
	Queued bool

	sent notification.Sent
}

// To reports whether notifiable is the one that received the notification,
// by its address and routes on the channels the notification used.
func (s Sent[T]) To(notifiable any) bool {
	return s.sent.To(notifiable)
}

// Message returns the message of type M that the notifiable received, as in
// notificationtest.Message[discord.Message](sent). It returns false when
// the notifiable received none.
func Message[M, T any](sent Sent[T]) (M, bool) {
	for _, message := range sent.Messages {
		if m, ok := message.(M); ok {
			return m, true
		}
	}
	var zero M

	return zero, false
}

// Sent returns each notification of type T, one for each notifiable that
// received it, in order.
func (f *Fake) Sent[T any]() []Sent[T] {
	var sent []Sent[T]
	for _, s := range f.recorded() {
		if n, ok := s.Notification.(T); ok {
			sent = append(sent, Sent[T]{Notification: n, Notifiable: s.Notifiable, Mail: s.Mail, Messages: s.Messages, Queued: s.Queued, sent: s})
		}
	}

	return sent
}

// AssertSent checks that a notification of type T was sent at least once,
// to one notifiable that every match, when there are any, accepts:
//
//	fake.AssertSent[notifications.InvoicePaid]()
//	fake.AssertSent(func(sent notificationtest.Sent[notifications.InvoicePaid]) bool { return sent.Queued })
func (f *Fake) AssertSent[T any](match ...func(sent Sent[T]) bool) {
	f.t.Helper()

	for _, sent := range f.Sent[T]() {
		if matches(sent, match) {
			return
		}
	}
	if len(match) > 0 {
		f.fail("no matching %s was sent", typeName[T]())
		return
	}
	f.fail("no %s was sent", typeName[T]())
}

// AssertSentTo checks that a notification of type T was sent to
// notifiable, and that every match, when there are any, accepts it.
// Notifiables are told apart by their address and routes, so the test's
// own copy of a user matches the one the handler loaded:
//
//	fake.AssertSentTo[notifications.InvoicePaid](customer)
//	fake.AssertSentTo(customer, func(sent notificationtest.Sent[notifications.InvoicePaid]) bool {
//		return sent.Mail.Subject == "Invoice #1 is paid"
//	})
func (f *Fake) AssertSentTo[T any](notifiable any, match ...func(sent Sent[T]) bool) {
	f.t.Helper()

	for _, sent := range f.Sent[T]() {
		if sent.To(notifiable) && matches(sent, match) {
			return
		}
	}
	if len(match) > 0 {
		f.fail("no matching %s was sent to the %T", typeName[T](), notifiable)
		return
	}
	f.fail("no %s was sent to the %T", typeName[T](), notifiable)
}

func matches[T any](sent Sent[T], match []func(Sent[T]) bool) bool {
	for _, m := range match {
		if !m(sent) {
			return false
		}
	}

	return true
}

// AssertNotSentTo checks that no notification of type T was sent to
// notifiable.
func (f *Fake) AssertNotSentTo[T any](notifiable any) {
	f.t.Helper()

	for _, sent := range f.Sent[T]() {
		if sent.To(notifiable) {
			f.fail("a %s was sent to the %T", typeName[T](), notifiable)

			return
		}
	}
}

// AssertSentTimes checks that notifications of type T reached exactly count
// notifiables.
func (f *Fake) AssertSentTimes[T any](count int) {
	f.t.Helper()

	if sent := len(f.Sent[T]()); sent != count {
		f.fail("want %s sent %d times, got %d", typeName[T](), count, sent)
	}
}

// AssertNotSent checks that no notification of type T was sent.
func (f *Fake) AssertNotSent[T any]() {
	f.t.Helper()

	f.AssertSentTimes[T](0)
}

// AssertNothingSent checks that no notification was sent.
func (f *Fake) AssertNothingSent() {
	f.t.Helper()

	if len(f.recorded()) > 0 {
		f.fail("want no notifications sent")
	}
}

func (f *Fake) recorded() []notification.Sent {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]notification.Sent(nil), f.sent...)
}

// fail fails the test, listing what the fake recorded.
func (f *Fake) fail(format string, args ...any) {
	f.t.Helper()

	recorded := f.recorded()
	lines := make([]string, len(recorded))
	for i, sent := range recorded {
		lines[i] = "\t" + sent.String()
	}
	if len(lines) == 0 {
		lines = []string{"\tnone"}
	}
	f.t.Errorf("%s\nrecorded notifications:\n%s", fmt.Sprintf(format, args...), strings.Join(lines, "\n"))
}

func typeName[T any]() string {
	return reflect.TypeFor[T]().String()
}
