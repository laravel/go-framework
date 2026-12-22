package mailtest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
)

// recorder is a testing.TB that keeps the failures reported to it.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

type welcome struct{ name string }

func (w welcome) Build(context.Context) mail.Message {
	return mail.Message{Subject: "Welcome, " + w.name}
}

type receipt struct{}

func (receipt) Build(context.Context) mail.Message { return mail.Message{Subject: "Receipt"} }

func send(t *testing.T, client *laraveltest.Client, mailables ...mail.Mailable) {
	t.Helper()
	for _, m := range mailables {
		if err := mail.To(mail.Address{Email: "taylor@laravel.com"}).Send(client.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAssertionsPassForWhatWasSent(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	fake := mailtest.New(client)
	send(t, client, welcome{"Taylor"}, welcome{"Abigail"})

	fake.AssertSent[welcome]()
	fake.AssertSent(func(m welcome, email *mail.Email) bool {
		return m.name == "Abigail" && email.Subject == "Welcome, Abigail" && email.HasTo("taylor@laravel.com")
	})
	fake.AssertSentTimes[welcome](2)
	fake.AssertNotSent[receipt]()
	if sent := fake.Sent[welcome](); len(sent) != 2 || sent[1].Mailable.name != "Abigail" {
		t.Errorf("Sent returned %+v", sent)
	}
}

func TestAssertionsFailWithWhatWasSent(t *testing.T) {
	failing := &recorder{TB: t}
	client := laraveltest.New(failing, laravel.Options{})
	fake := mailtest.New(client)
	send(t, client, welcome{"Taylor"})

	fake.AssertSent[receipt]()
	fake.AssertSent(func(m welcome, _ *mail.Email) bool { return m.name == "Abigail" })
	fake.AssertSentTimes[welcome](2)
	fake.AssertNotSent[welcome]()
	fake.AssertNothingSent()

	want := []string{
		"expected a mailtest_test.receipt to be sent, but none was",
		"expected a matching mailtest_test.welcome to be sent",
		"expected mailtest_test.welcome to be sent 2 times, but it was sent 1 times",
		"expected no mailtest_test.welcome to be sent, but 1 were",
		"expected no email, but 1 were sent",
	}
	if len(failing.failures) != len(want) {
		t.Fatalf("got %d failures, want %d: %q", len(failing.failures), len(want), failing.failures)
	}
	for i, failure := range failing.failures {
		if !strings.Contains(failure, want[i]) || (i != 3 && !strings.Contains(failure, `mailtest_test.welcome to taylor@laravel.com: "Welcome, Taylor"`)) {
			t.Errorf("failure %d is %q, want it to contain %q and the sent email", i, failure, want[i])
		}
	}
}

func TestAssertSentAndAssertQueuedCheckEveryMatchFunction(t *testing.T) {
	failing := &recorder{TB: t}
	client := laraveltest.New(failing, laravel.Options{})
	fake := mailtest.New(client)
	send(t, client, welcome{"Taylor"})
	if err := mail.To(mail.Address{Email: "taylor@laravel.com"}).Queue(client.Context(), welcome{"Taylor"}); err != nil {
		t.Fatal(err)
	}

	fake.AssertSent(
		func(m welcome, _ *mail.Email) bool { return m.name == "Taylor" },
		func(_ welcome, email *mail.Email) bool { return email.HasTo("taylor@laravel.com") },
	)
	fake.AssertQueued(
		func(m welcome, _ mail.QueuedEmail) bool { return m.name == "Taylor" },
		func(_ welcome, email mail.QueuedEmail) bool { return email.HasTo("taylor@laravel.com") },
	)
	if len(failing.failures) != 0 {
		t.Fatalf("matching predicates failed: %q", failing.failures)
	}

	fake.AssertSent(
		func(m welcome, _ *mail.Email) bool { return m.name == "Taylor" },
		func(_ welcome, email *mail.Email) bool { return email.HasTo("abigail@laravel.com") },
	)
	fake.AssertQueued(
		func(m welcome, _ mail.QueuedEmail) bool { return m.name == "Taylor" },
		func(_ welcome, email mail.QueuedEmail) bool { return email.HasTo("abigail@laravel.com") },
	)
	if len(failing.failures) != 2 {
		t.Fatalf("got %d failures, want 2 (one for AssertSent and one for AssertQueued): %q", len(failing.failures), failing.failures)
	}
}
