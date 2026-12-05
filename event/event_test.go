package event_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
)

type orderPlaced struct{}

var errReserve = errors.New("the warehouse is closed")

// dispatchInATransaction dispatches orderPlaced to a reserving listener that
// fails at dispatch and an emailing listener that waits for the commit, inside
// a transaction that commits anyway. It returns what the listeners heard.
func dispatchInATransaction(t *testing.T, continueOnError bool) []string {
	t.Helper()
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var heard []string
	reserve := event.ListenAtDispatch(func(context.Context, orderPlaced) error {
		heard = append(heard, "reserved")
		return errReserve
	})
	if continueOnError {
		reserve = reserve.ContinueOnError()
	}
	dispatcher := event.New([]event.Listener{reserve, event.Listen(func(context.Context, orderPlaced) error {
		heard = append(heard, "emailed")
		return nil
	})})

	if err := db.Transaction(conn.Context(t.Context()), func(ctx context.Context) error {
		if err := dispatcher.Dispatch(ctx, orderPlaced{}); !errors.Is(err, errReserve) {
			t.Errorf("Dispatch returned %v, want the reserving listener's error", err)
		}
		heard = append(heard, "committing")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return heard
}

// A transaction from AsCommitted, as laraveltest.RefreshDatabase gives, runs
// after-commit listeners at once, so their error comes back as it is.
func TestAnAfterCommitListenersErrorComesBackAsItIs(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	dispatcher := event.New([]event.Listener{event.Listen(func(context.Context, orderPlaced) error { return errReserve })})

	if err := dispatcher.Dispatch(tx.AsCommitted().Context(t.Context()), orderPlaced{}); err != errReserve {
		t.Errorf("Dispatch returned %#v, want the listener's own error", err)
	}
}

func TestAListenerThatContinuesOnErrorInATransactionLetsTheOthersRunAfterTheCommit(t *testing.T) {
	if heard, want := dispatchInATransaction(t, true), []string{"reserved", "committing", "emailed"}; !slices.Equal(heard, want) {
		t.Errorf("heard %v, want %v", heard, want)
	}
	if heard, want := dispatchInATransaction(t, false), []string{"reserved", "committing"}; !slices.Equal(heard, want) {
		t.Errorf("without ContinueOnError, heard %v, want %v", heard, want)
	}
}
