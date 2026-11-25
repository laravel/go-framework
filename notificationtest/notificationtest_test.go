package notificationtest_test

import (
	"fmt"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/notification"
	"go.laravel.com/notificationtest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type user struct {
	ID    int
	Email string
}

func (u *user) MailAddress() mail.Address {
	return mail.Address{Email: u.Email}
}

type invoicePaid struct {
	Invoice int
}

func (n invoicePaid) Messages(*user) (notification.Messages, error) {
	return notification.Messages{Mail: mail.Message{Subject: fmt.Sprintf("Invoice #%d is paid", n.Invoice), Text: "Thanks."}}, nil
}

type invoiceOverdue struct{}

func (invoiceOverdue) Messages(*user) (notification.Messages, error) {
	return notification.Messages{Mail: mail.Message{Subject: "Invoice overdue", Text: "Please pay."}}, nil
}

var users = map[string]*user{
	"1": {ID: 1, Email: "taylor@laravel.com"},
	"2": {ID: 2, Email: "abigail@laravel.com"},
}

func pay(r *web.Request) *web.Response {
	customer := users[r.PathValue("user")]
	if err := notification.Send(r, invoicePaid{Invoice: 7}, customer); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

func app(t testing.TB) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/users/{user}/pay", pay)
		}},
	})
}

func TestTheNotificationFakeKeepsEmailFromTheMailFake(t *testing.T) {
	client := app(t)
	emails := mailtest.New(client)
	notifications := notificationtest.New(client)

	client.Post("/api/users/1/pay", nil).AssertNoContent()

	notifications.AssertSentTimes[invoicePaid](1)
	emails.AssertNothingSent()
}

func TestWithoutTheNotificationFakeEmailReachesTheMailFake(t *testing.T) {
	client := app(t)
	emails := mailtest.New(client)

	client.Post("/api/users/1/pay", nil).AssertNoContent()

	emails.AssertSent(func(_ mail.Message, email *mail.Email) bool {
		return email.HasTo("taylor@laravel.com") && email.Subject == "Invoice #7 is paid"
	})
}

func TestTheFakeRecordsWhatAHandlerSent(t *testing.T) {
	client := app(t)
	notifications := notificationtest.New(client)

	client.Post("/api/users/1/pay", nil).AssertNoContent()

	notifications.AssertSent[invoicePaid]()
	notifications.AssertSentTo[invoicePaid](&user{ID: 1, Email: "taylor@laravel.com"})
	notifications.AssertSentTo(users["1"], func(sent notificationtest.Sent[invoicePaid]) bool {
		message, ok := sent.Mail.Mailable.(mail.Message)

		return sent.Notification.Invoice == 7 && sent.Mail.Subject == "Invoice #7 is paid" && ok && message.Text == "Thanks."
	})
	notifications.AssertNotSentTo[invoicePaid](users["2"])
	notifications.AssertSentTimes[invoicePaid](1)
	notifications.AssertNotSent[invoiceOverdue]()
}

// recorder is a testing.TB that keeps the failures reported to it, to test
// the assertions that fail.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestFailingAssertionsListWhatWasSent(t *testing.T) {
	failing := &recorder{TB: t}
	client := app(failing)
	notifications := notificationtest.New(client)

	client.Post("/api/users/1/pay", nil).AssertNoContent()

	notifications.AssertSentTo[invoicePaid](users["2"])
	notifications.AssertNotSentTo[invoicePaid](users["1"])
	notifications.AssertSentTimes[invoicePaid](2)
	notifications.AssertSent[invoiceOverdue]()
	notifications.AssertNothingSent()
	notifications.AssertSent(func(sent notificationtest.Sent[invoicePaid]) bool { return sent.Queued })
	notifications.AssertSentTo(users["1"], func(sent notificationtest.Sent[invoicePaid]) bool { return sent.Notification.Invoice == 8 })

	if len(failing.failures) != 7 {
		t.Fatalf("%d assertions failed, want 7: %q", len(failing.failures), failing.failures)
	}
	for _, failure := range failing.failures {
		if !strings.Contains(failure, `notificationtest_test.invoicePaid by mail to taylor@laravel.com: "Invoice #7 is paid"`) {
			t.Errorf("the failure %q doesn't list the recorded notification", failure)
		}
	}
}

func TestTheFakeStillRendersEveryMessage(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/broken", func(r *web.Request) *web.Response {
				return web.Fail(notification.Send(r, invoicePaid{Invoice: 7}, &user{Email: "taylor at laravel.com"}))
			})
		}},
	})
	notifications := notificationtest.New(client)

	client.Post("/api/broken", nil).AssertStatus(500)

	notifications.AssertNothingSent()
}
