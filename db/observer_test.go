package db_test

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/internal/scope"
)

func TestObserveTransactionOutsideTransactionReturnsFalse(t *testing.T) {
	if obs, ok := db.ObserveTransaction(t.Context()); ok || obs != nil {
		t.Fatalf("ObserveTransaction(t.Context()) = (%v, %t), want (nil, false)", obs, ok)
	}

	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := conn.Context(t.Context())
	if obs, ok := db.ObserveTransaction(ctx); ok || obs != nil {
		t.Fatalf("ObserveTransaction(pool ctx) = (%v, %t), want (nil, false)", obs, ok)
	}
	if obs, ok := conn.Observe(); ok || obs != nil {
		t.Fatalf("pool.Observe() = (%v, %t), want (nil, false)", obs, ok)
	}

	var nilObs *db.TransactionObserver
	if outcome, ok := nilObs.Outcome(); ok || outcome != 0 {
		t.Fatalf("nil.Outcome() = (%v, %t), want (0, false)", outcome, ok)
	}

	for _, tc := range []struct {
		outcome db.TransactionOutcome
		want    string
	}{
		{0, ""},
		{db.TransactionCommitted, "committed"},
		{db.TransactionRolledBack, "rolled back"},
		{db.TransactionUnknown, "unknown"},
	} {
		if got := tc.outcome.String(); got != tc.want {
			t.Errorf("%d.String() = %q, want %q", tc.outcome, got, tc.want)
		}
	}
}

func TestObserveTransactionLifecycleAcrossDialects(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())

		t.Run("commit", func(t *testing.T) {
			var obs1, obs2 *db.TransactionObserver
			var outsideOK bool
			err := db.Transaction(ctx, func(ctx context.Context) error {
				var ok bool
				obs1, ok = db.ObserveTransaction(ctx)
				if !ok {
					t.Fatal("ObserveTransaction = false inside transaction")
				}
				obs2, ok = db.From(ctx).Observe()
				if !ok {
					t.Fatal("tx.Observe = false inside transaction")
				}
				_, outsideOK = db.ObserveTransaction(db.Outside(ctx))

				if outcome, done := obs1.Outcome(); done || outcome != 0 {
					t.Errorf("Outcome inside transaction = (%v, %t), want (0, false)", outcome, done)
				}
				select {
				case <-obs1.Done():
					t.Error("Done closed before commit")
				default:
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if outsideOK {
				t.Error("ObserveTransaction(db.Outside(ctx)) = true, want false")
			}

			for _, obs := range []*db.TransactionObserver{obs1, obs2} {
				if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionCommitted {
					t.Errorf("Outcome after commit = (%v, %t), want (committed, true)", outcome, ok)
				}
				outcome, err := obs.Wait(ctx)
				if err != nil || outcome != db.TransactionCommitted {
					t.Errorf("Wait after commit = (%v, %v), want (committed, nil)", outcome, err)
				}
			}

			// Wait returns the resolved outcome immediately even if ctx is already canceled.
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if outcome, err := obs1.Wait(canceled); err != nil || outcome != db.TransactionCommitted {
				t.Errorf("Wait(canceled) after commit = (%v, %v), want (committed, nil)", outcome, err)
			}
		})

		t.Run("rollback on error", func(t *testing.T) {
			var obs *db.TransactionObserver
			sentinel := errors.New("abort")
			err := db.Transaction(ctx, func(ctx context.Context) error {
				var ok bool
				obs, ok = db.ObserveTransaction(ctx)
				if !ok {
					t.Fatal("ObserveTransaction = false inside transaction")
				}
				return sentinel
			})
			if !errors.Is(err, sentinel) {
				t.Fatalf("Transaction returned %v, want %v", err, sentinel)
			}
			if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("Outcome after rollback = (%v, %t), want (rolled back, true)", outcome, ok)
			}
			if outcome, err := obs.Wait(ctx); err != nil || outcome != db.TransactionRolledBack {
				t.Errorf("Wait after rollback = (%v, %v), want (rolled back, nil)", outcome, err)
			}
		})

		t.Run("rollback on panic", func(t *testing.T) {
			var obs *db.TransactionObserver
			var panicked any
			func() {
				defer func() { panicked = recover() }()
				_ = db.Transaction(ctx, func(ctx context.Context) error {
					obs, _ = db.ObserveTransaction(ctx)
					panic("boom")
				})
			}()
			if panicked != "boom" {
				t.Fatalf("recovered = %v, want boom", panicked)
			}
			if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("Outcome after panic = (%v, %t), want (rolled back, true)", outcome, ok)
			}
		})

		t.Run("manual begin commit and rollback", func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			obs, ok := tx.Observe()
			if !ok {
				t.Fatal("tx.Observe() = false")
			}

			waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			defer cancel()
			if outcome, err := obs.Wait(waitCtx); !errors.Is(err, context.DeadlineExceeded) || outcome != 0 {
				t.Errorf("Wait before commit = (%v, %v), want (0, DeadlineExceeded)", outcome, err)
			}

			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("Outcome after Commit = (%v, %t), want (committed, true)", outcome, ok)
			}
			// Observing after Commit returns an already-resolved observer.
			late, ok := tx.Observe()
			if !ok {
				t.Fatal("tx.Observe() after Commit = false")
			}
			if outcome, ok := late.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("late.Outcome() = (%v, %t), want (committed, true)", outcome, ok)
			}

			tx2, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			obs2, ok := tx2.Observe()
			if !ok {
				t.Fatal("tx2.Observe() = false")
			}
			if err := tx2.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if outcome, ok := obs2.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("Outcome after Rollback = (%v, %t), want (rolled back, true)", outcome, ok)
			}
		})

		t.Run("after commit callback runs after committed outcome", func(t *testing.T) {
			app := &reporter{}
			scoped := scope.With(ctx, app)
			var obs *db.TransactionObserver
			var seenInCallback db.TransactionOutcome
			var doneInCallback bool

			err := db.Transaction(scoped, func(ctx context.Context) error {
				obs, _ = db.ObserveTransaction(ctx)
				return db.AfterCommit(ctx, func(context.Context) error {
					seenInCallback, doneInCallback = obs.Outcome()
					return errors.New("webhook failed")
				})
			})
			if err != nil {
				t.Fatalf("Transaction returned %v, want nil", err)
			}
			if !doneInCallback || seenInCallback != db.TransactionCommitted {
				t.Errorf("Outcome inside AfterCommit = (%v, %t), want (committed, true)", seenInCallback, doneInCallback)
			}
			if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("Outcome after failed AfterCommit = (%v, %t), want (committed, true)", outcome, ok)
			}
		})
	})
}

func TestObserveTransactionSavepointsAndAsCommitted(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())

		t.Run("released savepoint waits for outermost commit", func(t *testing.T) {
			var outerObs, innerObs, rolledObs *db.TransactionObserver
			err := db.Transaction(ctx, func(ctx context.Context) error {
				outerObs, _ = db.ObserveTransaction(ctx)

				if err := db.Transaction(ctx, func(ctx context.Context) error {
					innerObs, _ = db.ObserveTransaction(ctx)
					return nil
				}); err != nil {
					return err
				}
				if outcome, done := innerObs.Outcome(); done || outcome != 0 {
					t.Errorf("released savepoint Outcome before outer commit = (%v, %t), want (0, false)", outcome, done)
				}

				_ = db.Transaction(ctx, func(ctx context.Context) error {
					rolledObs, _ = db.ObserveTransaction(ctx)
					return errors.New("inner failed")
				})
				if outcome, done := rolledObs.Outcome(); !done || outcome != db.TransactionRolledBack {
					t.Errorf("rolled-back savepoint Outcome = (%v, %t), want (rolled back, true)", outcome, done)
				}
				if _, done := outerObs.Outcome(); done {
					t.Error("outer observer resolved before outer commit")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			if outcome, ok := outerObs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("outer Outcome = (%v, %t), want (committed, true)", outcome, ok)
			}
			if outcome, ok := innerObs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("released savepoint Outcome after outer commit = (%v, %t), want (committed, true)", outcome, ok)
			}
			if outcome, ok := rolledObs.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("rolled-back savepoint Outcome after outer commit = (%v, %t), want (rolled back, true)", outcome, ok)
			}
		})

		t.Run("released savepoint resolves rolled back when enclosing rolls back", func(t *testing.T) {
			var outerObs, midObs, deepObs *db.TransactionObserver
			err := db.Transaction(ctx, func(ctx context.Context) error {
				outerObs, _ = db.ObserveTransaction(ctx)
				_ = db.Transaction(ctx, func(ctx context.Context) error {
					midObs, _ = db.ObserveTransaction(ctx)
					if err := db.Transaction(ctx, func(ctx context.Context) error {
						deepObs, _ = db.ObserveTransaction(ctx)
						return nil
					}); err != nil {
						return err
					}
					if _, done := deepObs.Outcome(); done {
						t.Error("deep savepoint resolved before mid finished")
					}
					return errors.New("mid failed")
				})

				if outcome, done := midObs.Outcome(); !done || outcome != db.TransactionRolledBack {
					t.Errorf("mid Outcome = (%v, %t), want (rolled back, true)", outcome, done)
				}
				if outcome, done := deepObs.Outcome(); !done || outcome != db.TransactionRolledBack {
					t.Errorf("deep Outcome after mid rollback = (%v, %t), want (rolled back, true)", outcome, done)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if outcome, ok := outerObs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("outer Outcome = (%v, %t), want (committed, true)", outcome, ok)
			}
		})

		t.Run("outer rollback resolves released savepoint", func(t *testing.T) {
			var outerObs, innerObs *db.TransactionObserver
			_ = db.Transaction(ctx, func(ctx context.Context) error {
				outerObs, _ = db.ObserveTransaction(ctx)
				if err := db.Transaction(ctx, func(ctx context.Context) error {
					innerObs, _ = db.ObserveTransaction(ctx)
					return nil
				}); err != nil {
					return err
				}
				return errors.New("outer failed")
			})

			if outcome, ok := outerObs.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("outer Outcome = (%v, %t), want (rolled back, true)", outcome, ok)
			}
			if outcome, ok := innerObs.Outcome(); !ok || outcome != db.TransactionRolledBack {
				t.Errorf("inner Outcome = (%v, %t), want (rolled back, true)", outcome, ok)
			}
		})

		t.Run("as committed treats savepoints as outermost", func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

			committed := tx.AsCommitted()
			committedCtx := committed.Context(ctx)
			if obs, ok := committed.Observe(); ok || obs != nil {
				t.Fatalf("committed.Observe() = (%v, %t), want (nil, false)", obs, ok)
			}
			if obs, ok := db.ObserveTransaction(committedCtx); ok || obs != nil {
				t.Fatalf("ObserveTransaction(committed) = (%v, %t), want (nil, false)", obs, ok)
			}

			var appObs, nestedObs *db.TransactionObserver
			var queryErr error
			var wg sync.WaitGroup
			err = db.Transaction(committedCtx, func(ctx context.Context) error {
				var ok bool
				appObs, ok = db.ObserveTransaction(ctx)
				if !ok {
					t.Fatal("ObserveTransaction = false inside AsCommitted transaction")
				}
				if err := db.Transaction(ctx, func(ctx context.Context) error {
					nestedObs, _ = db.ObserveTransaction(ctx)
					return nil
				}); err != nil {
					return err
				}
				if _, done := nestedObs.Outcome(); done {
					t.Error("nested savepoint resolved before app transaction committed")
				}

				outside := db.Outside(ctx)
				wg.Go(func() {
					if _, err := appObs.Wait(t.Context()); err != nil {
						queryErr = err
						return
					}
					_, queryErr = db.SelectOne[int](outside, "select 1")
				})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			wg.Wait()
			if queryErr != nil {
				t.Errorf("query on Outside(ctx) after AsCommitted observer woke failed: %v", queryErr)
			}
			if outcome, ok := appObs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("appObs.Outcome() = (%v, %t), want (committed, true)", outcome, ok)
			}
			if outcome, ok := nestedObs.Outcome(); !ok || outcome != db.TransactionCommitted {
				t.Errorf("nestedObs.Outcome() = (%v, %t), want (committed, true)", outcome, ok)
			}
		})
	})
}

func TestObserveTransactionReturnsConnectionToPoolBeforeWaking(t *testing.T) {
	conn, err := db.Open(db.Config{
		URL:            "sqlite://" + filepath.Join(t.TempDir(), "single.sqlite"),
		MaxConnections: 1,
	}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := conn.Context(t.Context())
	if _, err := conn.Exec(ctx, "create table items (id integer primary key, name text not null)"); err != nil {
		t.Fatal(err)
	}

	t.Run("commit", func(t *testing.T) {
		var outcome db.TransactionOutcome
		var count int
		var waitErr error
		var wg sync.WaitGroup

		err := db.Transaction(ctx, func(ctx context.Context) error {
			if _, err := db.Exec(ctx, "insert into items (name) values (?)", "committed"); err != nil {
				return err
			}
			obs, ok := db.ObserveTransaction(ctx)
			if !ok {
				t.Fatal("ObserveTransaction = false")
			}
			outside := db.Outside(ctx)
			wg.Go(func() {
				outcome, waitErr = obs.Wait(t.Context())
				if waitErr != nil {
					return
				}
				queryCtx, cancel := context.WithTimeout(outside, 2*time.Second)
				defer cancel()
				count, waitErr = db.SelectOne[int](queryCtx, "select count(*) from items where name = ?", "committed")
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if waitErr != nil {
			t.Fatalf("waking goroutine failed: %v", waitErr)
		}
		if outcome != db.TransactionCommitted || count != 1 {
			t.Errorf("got (outcome=%v, count=%d), want (committed, 1)", outcome, count)
		}
	})

	t.Run("rollback", func(t *testing.T) {
		var outcome db.TransactionOutcome
		var count int
		var waitErr error
		var wg sync.WaitGroup

		_ = db.Transaction(ctx, func(ctx context.Context) error {
			if _, err := db.Exec(ctx, "insert into items (name) values (?)", "rolled-back"); err != nil {
				return err
			}
			obs, ok := db.ObserveTransaction(ctx)
			if !ok {
				t.Fatal("ObserveTransaction = false")
			}
			outside := db.Outside(ctx)
			wg.Go(func() {
				outcome, waitErr = obs.Wait(t.Context())
				if waitErr != nil {
					return
				}
				queryCtx, cancel := context.WithTimeout(outside, 2*time.Second)
				defer cancel()
				count, waitErr = db.SelectOne[int](queryCtx, "select count(*) from items where name = ?", "rolled-back")
			})
			return errors.New("abort")
		})
		wg.Wait()
		if waitErr != nil {
			t.Fatalf("waking goroutine failed: %v", waitErr)
		}
		if outcome != db.TransactionRolledBack || count != 0 {
			t.Errorf("got (outcome=%v, count=%d), want (rolled back, 0)", outcome, count)
		}
	})
}

func TestObserveTransactionRetriesRecordEachAttemptSeparately(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := conn.Context(t.Context())
	var observers []*db.TransactionObserver
	attempts := 0

	err = db.TransactionWithAttempts(ctx, 2, func(ctx context.Context) error {
		attempts++
		obs, ok := db.ObserveTransaction(ctx)
		if !ok {
			t.Fatal("ObserveTransaction = false")
		}
		observers = append(observers, obs)
		if attempts == 1 {
			return &db.QueryError{SQL: "update", Err: errors.New("deadlock"), Failure: db.Deadlock}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(observers) != 2 {
		t.Fatalf("got %d observers, want 2", len(observers))
	}
	if outcome, ok := observers[0].Outcome(); !ok || outcome != db.TransactionRolledBack {
		t.Errorf("attempt 1 outcome = (%v, %t), want (rolled back, true)", outcome, ok)
	}
	if outcome, ok := observers[1].Outcome(); !ok || outcome != db.TransactionCommitted {
		t.Errorf("attempt 2 outcome = (%v, %t), want (committed, true)", outcome, ok)
	}
}

func TestObserveTransactionCommitFailures(t *testing.T) {
	t.Run("sqlite deferred foreign key violation resolves rolled back", func(t *testing.T) {
		conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		ctx := conn.Context(t.Context())
		if _, err := conn.Exec(ctx, "create table parents (id integer primary key)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "create table children (id integer primary key, parent_id integer not null references parents(id) deferrable initially deferred)"); err != nil {
			t.Fatal(err)
		}

		var obs *db.TransactionObserver
		err = db.Transaction(ctx, func(ctx context.Context) error {
			obs, _ = db.ObserveTransaction(ctx)
			_, err := db.Exec(ctx, "insert into children (parent_id) values (?)", 999)
			return err
		})
		if err == nil {
			t.Fatal("expected deferred FK commit failure, got nil")
		}
		if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionRolledBack {
			t.Errorf("Outcome after deferred FK commit failure = (%v, %t), want (rolled back, true)", outcome, ok)
		}
	})

	t.Run("sqlite insert or rollback resolves rolled back", func(t *testing.T) {
		conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		ctx := conn.Context(t.Context())
		if _, err := conn.Exec(ctx, "create table uniq (id integer primary key, code text unique)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "insert into uniq (code) values ('dup')"); err != nil {
			t.Fatal(err)
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		obs, _ := tx.Observe()
		if _, err := tx.Exec(ctx, "insert or rollback into uniq (code) values ('dup')"); err == nil {
			t.Fatal("expected unique violation")
		}
		if err := tx.Commit(ctx); err == nil {
			t.Fatal("expected Commit to fail after ON CONFLICT ROLLBACK")
		}
		if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionRolledBack {
			t.Errorf("Outcome after ON CONFLICT ROLLBACK = (%v, %t), want (rolled back, true)", outcome, ok)
		}
	})

	t.Run("canceled begin context resolves rolled back", func(t *testing.T) {
		conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		beginCtx, cancel := context.WithCancel(t.Context())
		tx, err := conn.Begin(beginCtx)
		if err != nil {
			t.Fatal(err)
		}
		obs, _ := tx.Observe()
		cancel()

		// Wait until database/sql's background rollback finishes so Commit sees sql.ErrTxDone.
		deadline := time.Now().Add(2 * time.Second)
		var commitErr error
		for time.Now().Before(deadline) {
			if _, err := tx.Exec(t.Context(), "select 1"); err != nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		commitErr = tx.Commit(t.Context())
		if commitErr == nil {
			t.Fatal("expected Commit to fail after beginCtx cancel")
		}
		if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionRolledBack {
			t.Errorf("Outcome after canceled beginCtx = (%v, %t), want (rolled back, true)", outcome, ok)
		}
	})

	t.Run("unknown commit error resolves unknown and rejects AfterCommit", func(t *testing.T) {
		conn, err := db.Open(db.Config{URL: "commitfail://test"}, commitFailDriver{commitErr: io.ErrUnexpectedEOF})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		ctx := conn.Context(t.Context())
		var obs *db.TransactionObserver
		var savedCtx context.Context
		err = db.Transaction(ctx, func(ctx context.Context) error {
			savedCtx = ctx
			obs, _ = db.ObserveTransaction(ctx)
			return nil
		})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Transaction returned %v, want io.ErrUnexpectedEOF", err)
		}
		if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionUnknown {
			t.Errorf("Outcome = (%v, %t), want (unknown, true)", outcome, ok)
		}
		afterErr := db.AfterCommit(savedCtx, func(context.Context) error { return nil })
		if afterErr == nil || !strings.Contains(afterErr.Error(), "unknown") {
			t.Errorf("AfterCommit after unknown outcome = %v, want error mentioning unknown", afterErr)
		}
	})

	t.Run("postgres commit failures", func(t *testing.T) {
		rawURL := os.Getenv("LARAVEL_TEST_POSTGRES_URL")
		if rawURL == "" {
			t.Skip("LARAVEL_TEST_POSTGRES_URL isn't set")
		}

		conn, err := db.Open(db.Config{URL: rawURL}, postgres.Driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		ctx := conn.Context(t.Context())
		_, _ = conn.Exec(ctx, "drop table if exists obs_children")
		_, _ = conn.Exec(ctx, "drop table if exists obs_parents")
		if _, err := conn.Exec(ctx, "create table obs_parents (id integer primary key)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "create table obs_children (id integer primary key, parent_id integer not null references obs_parents(id) deferrable initially deferred)"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = conn.Exec(context.Background(), "drop table if exists obs_children")
			_, _ = conn.Exec(context.Background(), "drop table if exists obs_parents")
		})

		// Deferred FK violation on COMMIT -> RolledBack.
		var deferredObs *db.TransactionObserver
		err = db.Transaction(ctx, func(ctx context.Context) error {
			deferredObs, _ = db.ObserveTransaction(ctx)
			_, err := db.Exec(ctx, "insert into obs_children (id, parent_id) values (?, ?)", 1, 999)
			return err
		})
		if err == nil {
			t.Fatal("expected deferred FK commit error")
		}
		if outcome, ok := deferredObs.Outcome(); !ok || outcome != db.TransactionRolledBack {
			t.Errorf("deferred FK outcome = (%v, %t), want (rolled back, true)", outcome, ok)
		}

		// Aborted tx committed manually -> pgx.ErrTxCommitRollback -> RolledBack.
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		abortedObs, _ := tx.Observe()
		if _, err := tx.Exec(ctx, "select 1/0"); err == nil {
			t.Fatal("expected division by zero error")
		}
		if err := tx.Commit(ctx); err == nil {
			t.Fatal("expected Commit on aborted tx to fail")
		}
		if outcome, ok := abortedObs.Outcome(); !ok || outcome != db.TransactionRolledBack {
			t.Errorf("aborted tx Commit outcome = (%v, %t), want (rolled back, true)", outcome, ok)
		}

		// Terminated backend before COMMIT -> LostConnection -> Unknown.
		txKill, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		killObs, _ := txKill.Observe()
		pid, err := txKill.SelectOne[int](ctx, "select pg_backend_pid()")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "select pg_terminate_backend(?)", pid); err != nil {
			t.Fatal(err)
		}
		if err := txKill.Commit(ctx); err == nil {
			t.Fatal("expected Commit on terminated backend to fail")
		}
		if outcome, ok := killObs.Outcome(); !ok || outcome != db.TransactionUnknown {
			t.Errorf("terminated backend Commit outcome = (%v, %t), want (unknown, true)", outcome, ok)
		}
	})

	t.Run("mysql killed connection before commit resolves unknown", func(t *testing.T) {
		rawURL := os.Getenv("LARAVEL_TEST_MYSQL_URL")
		if rawURL == "" {
			t.Skip("LARAVEL_TEST_MYSQL_URL isn't set")
		}

		conn, err := db.Open(db.Config{URL: rawURL}, mysql.Driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		ctx := conn.Context(t.Context())
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		obs, _ := tx.Observe()
		connID, err := tx.SelectOne[int64](ctx, "select connection_id()")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "kill ?", connID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err == nil {
			t.Fatal("expected Commit on killed MySQL connection to fail")
		}
		if outcome, ok := obs.Outcome(); !ok || outcome != db.TransactionUnknown {
			t.Errorf("killed MySQL Commit outcome = (%v, %t), want (unknown, true)", outcome, ok)
		}
	})
}

type commitFailDriver struct {
	commitErr error
}

func (d commitFailDriver) Schemes() []string { return []string{"commitfail"} }
func (d commitFailDriver) Open(db.Config) (*sql.DB, db.Dialect, error) {
	return sql.OpenDB(commitFailConnector(d)), db.SQLite, nil
}
func (d commitFailDriver) Failure(error) db.Failure { return db.LostConnection }
func (d commitFailDriver) Code(error) string        { return "" }

type commitFailConnector struct{ commitErr error }

func (c commitFailConnector) Connect(context.Context) (sqldriver.Conn, error) {
	return commitFailConn(c), nil
}
func (c commitFailConnector) Driver() sqldriver.Driver { return nil }

type commitFailConn struct{ commitErr error }

func (commitFailConn) Prepare(string) (sqldriver.Stmt, error) { return nil, errors.New("unused") }
func (commitFailConn) Close() error                           { return nil }
func (c commitFailConn) Begin() (sqldriver.Tx, error)         { return commitFailTx{err: c.commitErr}, nil }

type commitFailTx struct{ err error }

func (t commitFailTx) Commit() error   { return t.err }
func (t commitFailTx) Rollback() error { return nil }
