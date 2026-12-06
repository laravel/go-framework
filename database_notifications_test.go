package laravel_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/laraveltest"
	"go.laravel.com/notification"
	"go.laravel.com/notificationtest"
)

// notifiedUser receives database notifications under the user morph name.
type notifiedUser struct {
	ID    int64
	Email string
}

func (notifiedUser) TableName() string { return "apptest_users" }

func (notifiedUser) MorphName() string { return "user" }

type invoicePaidData struct {
	InvoiceID int64 `json:"invoice_id"`
	Amount    int   `json:"amount"`
}

type invoicePaid struct {
	InvoiceID int64
	Amount    int
}

func (n invoicePaid) Messages(*notifiedUser) (notification.Messages, error) {
	return notification.Messages{Database: invoicePaidData(n)}, nil
}

var (
	taylor  = &notifiedUser{ID: 1, Email: "taylor@laravel.com"}
	abigail = &notifiedUser{ID: 2, Email: "abigail@laravel.com"}
)

// databaseNotificationClient returns an application whose database holds
// an empty notifications table.
func databaseNotificationClient(t *testing.T, cfg *config.Config, conn *db.DB) *laraveltest.Client {
	t.Helper()
	if err := conn.Schema().DropIfExists(t.Context(), "notifications"); err != nil {
		t.Fatal(err)
	}
	client := laraveltest.New(t, queueOptions(cfg))
	if err := notification.CreateTable(client.Context()); err != nil {
		t.Fatal(err)
	}

	return client
}

func TestTheDatabaseChannelStoresANotificationForEachNotifiable(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := databaseNotificationClient(t, cfg, conn)
		ctx := client.Context()

		if err := notification.Send(ctx, invoicePaid{InvoiceID: 7, Amount: 500}, taylor, abigail); err != nil {
			t.Fatal(err)
		}

		client.AssertDatabaseCount("notifications", 2)
		client.AssertDatabaseHas("notifications", db.Values{"type": "invoice_paid", "notifiable_type": "user", "notifiable_id": 2, "read_at": nil})
		stored, err := notification.Stored(taylor).Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(stored) != 1 || stored[0].Type != "invoice_paid" || stored[0].ReadAt != nil || stored[0].CreatedAt.IsZero() {
			t.Fatalf("Stored(taylor).Get = %+v, want one unread invoice_paid notification", stored)
		}
		var data invoicePaidData
		if err := json.Unmarshal(stored[0].Data, &data); err != nil {
			t.Fatal(err)
		}
		if data != (invoicePaidData{InvoiceID: 7, Amount: 500}) {
			t.Errorf("the stored data is %+v, want the invoice's", data)
		}
	})
}

func TestStoredNotificationsAreReadNewestFirstAndMarkedAsRead(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := databaseNotificationClient(t, cfg, conn)
		ctx := client.Context()
		for _, invoice := range []int64{1, 2, 3} {
			if err := notification.Send(ctx, invoicePaid{InvoiceID: invoice}, taylor); err != nil {
				t.Fatal(err)
			}
			client.Travel(time.Minute)
		}
		if err := notification.Send(ctx, invoicePaid{InvoiceID: 4}, abigail); err != nil {
			t.Fatal(err)
		}

		stored, err := notification.Stored(taylor).Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var invoices []int64
		for _, n := range stored {
			var data invoicePaidData
			if err := json.Unmarshal(n.Data, &data); err != nil {
				t.Fatal(err)
			}
			invoices = append(invoices, data.InvoiceID)
		}
		if len(invoices) != 3 || invoices[0] != 3 || invoices[2] != 1 {
			t.Fatalf("Stored(taylor).Get returned invoices %v, want 3, 2, 1", invoices)
		}

		if err := stored[2].MarkAsRead(ctx); err != nil || stored[2].ReadAt == nil {
			t.Fatalf("MarkAsRead = %v and left ReadAt %v", err, stored[2].ReadAt)
		}
		if marked, err := notification.Stored(taylor).Unread().MarkAsRead(ctx); err != nil || marked != 2 {
			t.Fatalf("Unread().MarkAsRead = %d, %v, want 2", marked, err)
		}
		if unread, err := notification.Stored(abigail).Unread().Count(ctx); err != nil || unread != 1 {
			t.Errorf("abigail has %d unread notifications (%v), want 1, since marking taylor's is only taylor's", unread, err)
		}
		newest, err := notification.Stored(taylor).Find(ctx, stored[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := newest.MarkAsUnread(ctx); err != nil || newest.ReadAt != nil {
			t.Fatalf("MarkAsUnread = %v and left ReadAt %v", err, newest.ReadAt)
		}
		read, err := notification.Stored(taylor).Read().Count(ctx)
		if err != nil || read != 2 {
			t.Errorf("taylor has %d read notifications (%v), want 2", read, err)
		}
		if unmarked, err := notification.Stored(taylor).MarkAsUnread(ctx); err != nil || unmarked != 2 {
			t.Errorf("MarkAsUnread = %d, %v, want 2", unmarked, err)
		}
	})
}

func TestFindingAStoredNotificationOnlyFindsTheNotifiablesOwn(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := databaseNotificationClient(t, cfg, conn)
		ctx := client.Context()
		if err := notification.Send(ctx, invoicePaid{InvoiceID: 1}, abigail); err != nil {
			t.Fatal(err)
		}
		stored, err := notification.Stored(abigail).Get(ctx)
		if err != nil || len(stored) != 1 {
			t.Fatalf("Stored(abigail).Get = %v, %v", stored, err)
		}

		var notFound *db.NotFoundError
		if _, err := notification.Stored(taylor).Find(ctx, stored[0].ID); !errors.As(err, &notFound) {
			t.Errorf("finding abigail's notification as taylor returned %v, want a *db.NotFoundError", err)
		}
		found, err := notification.Stored(abigail).Find(ctx, stored[0].ID)
		if err != nil || found.ID != stored[0].ID {
			t.Fatalf("Find = %+v, %v, want abigail's notification", found, err)
		}
		if err := found.Delete(ctx); err != nil {
			t.Fatal(err)
		}
		client.AssertDatabaseCount("notifications", 0)
	})
}

func TestAQueuedDatabaseNotificationIsStoredOnceWhenItsDeliveryRunsAgain(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		useQueueTables(t, cfg, conn)
		client := databaseNotificationClient(t, cfg, conn)
		ctx := client.Context()

		if err := notification.Queue(ctx, invoicePaid{InvoiceID: 9}, taylor); err != nil {
			t.Fatal(err)
		}
		client.AssertDatabaseCount("notifications", 0)
		client.Command("queue:work --stop-when-empty").AssertSuccessful()
		client.AssertDatabaseCount("notifications", 1)

		stored, err := notification.Stored(taylor).Get(ctx)
		if err != nil || len(stored) != 1 {
			t.Fatalf("Stored(taylor).Get = %v, %v", stored, err)
		}
		retried, err := json.Marshal(map[string]any{
			"route":   map[string]string{"type": "user", "id": "1"},
			"message": notification.DatabaseMessage{ID: stored[0].ID, Type: "invoice_paid", Data: stored[0].Data},
		})
		if err != nil {
			t.Fatal(err)
		}
		notifier := scope.Get[interface{ Notifier() *notification.Notifier }](ctx, "test").Notifier()
		if err := notifier.Deliver(ctx, "database", retried); err != nil {
			t.Fatal(err)
		}
		client.AssertDatabaseCount("notifications", 1)
	})
}

func TestTheNotificationFakeRecordsTheDatabaseMessage(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	fake := notificationtest.New(client)

	if err := notification.Send(client.Context(), invoicePaid{InvoiceID: 3, Amount: 20}, taylor); err != nil {
		t.Fatal(err)
	}

	fake.AssertSentTo[invoicePaid](taylor, func(sent notificationtest.Sent[invoicePaid]) bool {
		message, ok := sent.Message[notification.DatabaseMessage]()
		return ok && message.Type == "invoice_paid" && string(message.Data) == `{"invoice_id":3,"amount":20}`
	})
	fake.AssertNotSentTo[invoicePaid](abigail)
}

type plainRecipient struct{ Name string }

type welcome struct{}

func (welcome) Messages(plainRecipient) (notification.Messages, error) {
	return notification.Messages{Database: map[string]string{"text": "Welcome"}}, nil
}

func TestTheDatabaseChannelPanicsForANotifiableThatIsntAModel(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	defer func() {
		if recover() == nil {
			t.Error("sending a database notification to a struct without an ID didn't panic")
		}
	}()

	_ = notification.Send(client.Context(), welcome{}, plainRecipient{Name: "Taylor"})
}

func TestStoredPanicsForANilNotifiable(t *testing.T) {
	defer func() {
		if message := fmt.Sprint(recover()); !strings.Contains(message, "*laravel_test.notifiedUser is nil") {
			t.Errorf("Stored with a nil user panicked with %q, want it to say the user is nil", message)
		}
	}()

	var guest *notifiedUser
	notification.Stored(guest)
}
