package task_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/task"
	"go.laravel.com/web"
)

type key struct{}

func TestRunRunsTheFunctionsConcurrently(t *testing.T) {
	ctx := context.WithValue(t.Context(), key{}, "scope")
	var started sync.WaitGroup
	started.Add(2)
	var seen [2]any

	err := task.Run(ctx,
		func(ctx context.Context) error {
			started.Done()
			started.Wait()
			seen[0] = ctx.Value(key{})
			return nil
		},
		func(ctx context.Context) error {
			started.Done()
			started.Wait()
			seen[1] = ctx.Value(key{})
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if seen != [2]any{"scope", "scope"} {
		t.Errorf("the functions saw %v, want the caller's values", seen)
	}
}

func TestRunStopsTheOthersAtTheFirstError(t *testing.T) {
	declined := errors.New("the card was declined")
	var cause error

	err := task.Run(t.Context(),
		func(ctx context.Context) error {
			<-ctx.Done()
			cause = context.Cause(ctx)
			return ctx.Err()
		},
		func(context.Context) error { return declined },
	)
	if err != declined {
		t.Errorf("Run returned %v, want the failing function's error", err)
	}
	if cause != declined {
		t.Errorf("the other function's context ended with %v, want the error", cause)
	}
}

func TestAPanicIsAnError(t *testing.T) {
	err := task.Run(t.Context(), func(context.Context) error { panic("boom") })

	panicked, ok := errors.AsType[*web.PanicError](err)
	if !ok || panicked.Value != "boom" || len(panicked.Stack) == 0 {
		t.Fatalf("Run returned %#v, want a PanicError with its stack", err)
	}
	if status := web.StatusOf(err); status != http.StatusInternalServerError {
		t.Errorf("the panic responds with %d, want 500", status)
	}

	_, err = task.Go(t.Context(), func(context.Context) (int, error) { panic("boom") }).Wait()
	if _, ok := errors.AsType[*web.PanicError](err); !ok {
		t.Errorf("Wait returned %v, want a PanicError", err)
	}
}

func TestFirstReturnsTheFirstToFinish(t *testing.T) {
	stopped := make(chan error, 1)

	rates, err := task.First(t.Context(),
		func(ctx context.Context) (string, error) {
			<-ctx.Done()
			stopped <- ctx.Err()
			return "slow", nil
		},
		func(context.Context) (string, error) { return "fast", nil },
	)
	if rates != "fast" || err != nil {
		t.Errorf("First returned %q, %v, want the faster result", rates, err)
	}
	if err := <-stopped; err != context.Canceled {
		t.Errorf("the slower function's context ended with %v, want it canceled", err)
	}
}

func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		value, err := task.Timeout(t.Context(), time.Second, func(context.Context) (int, error) { return 42, nil })
		if value != 42 || err != nil {
			t.Errorf("Timeout returned %d, %v, want the function's result", value, err)
		}

		start := time.Now()
		_, err = task.Timeout(t.Context(), 3*time.Second, func(ctx context.Context) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})
		timedOut, ok := errors.AsType[*task.TimeoutError](err)
		if !ok || timedOut.Limit != 3*time.Second {
			t.Fatalf("Timeout returned %v, want a TimeoutError", err)
		}
		if waited := time.Since(start); waited != 3*time.Second {
			t.Errorf("Timeout waited %s, want the limit", waited)
		}
		if !errors.Is(err, context.DeadlineExceeded) || web.StatusOf(err) != http.StatusGatewayTimeout {
			t.Errorf("the error %v doesn't match DeadlineExceeded with a 504", err)
		}
		if err.Error() != "task: the work didn't finish within 3s" {
			t.Errorf("the message is %q", err.Error())
		}
	})
}

func TestAHandlerThatTimesOutRespondsWithA504(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
		route.Get("/rates", func(r *web.Request) *web.Response {
			_, err := task.Timeout(r, time.Millisecond, func(ctx context.Context) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			})

			return web.Fail(err)
		})
	}}})

	client.GetJSON("/api/rates").AssertStatus(http.StatusGatewayTimeout)
}

func TestTimeoutDoesntWaitForWorkThatIgnoresItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)

		start := time.Now()
		_, err := task.Timeout(t.Context(), time.Second, func(context.Context) (int, error) {
			<-release
			return 1, nil
		})
		if _, ok := errors.AsType[*task.TimeoutError](err); !ok || time.Since(start) != time.Second {
			t.Errorf("Timeout returned %v after %s, want a timeout after 1s", err, time.Since(start))
		}
	})
}

func TestTimeoutReturnsTheCallersCause(t *testing.T) {
	left := errors.New("the visitor left")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(left)

	_, err := task.Timeout(ctx, time.Hour, func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})
	if !errors.Is(err, left) || !errors.Is(err, context.Canceled) || err.Error() != left.Error() {
		t.Errorf("Timeout returned %v, want the caller's error and cause", err)
	}
}

func TestSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if err := task.Sleep(t.Context(), 500*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if slept := time.Since(start); slept != 500*time.Millisecond {
			t.Errorf("Sleep slept %s, want 500ms", slept)
		}

		left := errors.New("the visitor left")
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(time.Second, func() { cancel(left) })
		start = time.Now()
		if err := task.Sleep(ctx, time.Hour); !errors.Is(err, left) || !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Errorf("Sleep returned %v after %s, want the context's error and cause once the context ends", err, time.Since(start))
		}
	})
}

func TestGoReturnsItsResultToEachWait(t *testing.T) {
	release := make(chan struct{})
	orders := task.Go(t.Context(), func(context.Context) (int, error) {
		<-release
		return 3, nil
	})
	close(release)

	for range 2 {
		if n, err := orders.Wait(); n != 3 || err != nil {
			t.Errorf("Wait returned %d, %v, want 3", n, err)
		}
	}
}

func TestInsideATransactionWorkRunsConcurrentlyInTheTransaction(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite:" + filepath.Join(t.TempDir(), "app.db")}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.Exec(t.Context(), "create table posts (title text)"); err != nil {
		t.Fatal(err)
	}

	err = db.Transaction(conn.Context(t.Context()), func(ctx context.Context) error {
		// Each function waits for the other, so they finish only when they
		// run at the same time.
		var arrived sync.WaitGroup
		arrived.Add(2)
		met := make(chan struct{})
		go func() { arrived.Wait(); close(met) }()
		meet := func(ctx context.Context, title string) error {
			arrived.Done()
			select {
			case <-met:
			case <-time.After(5 * time.Second):
				return errors.New("the other function didn't run at the same time")
			}
			_, err := db.Exec(ctx, "insert into posts (title) values (?)", title)
			return err
		}
		err := task.Run(ctx,
			func(ctx context.Context) error { return meet(ctx, "Hello") },
			func(ctx context.Context) error { return meet(ctx, "World") },
		)
		if err != nil {
			return err
		}

		posts := task.Go(ctx, db.Table("posts").Count)
		if n, err := posts.Wait(); n != 2 || err != nil {
			t.Errorf("the task counted %d posts, %v, want the transaction's two inserts", n, err)
		}

		titles, err := task.Map(ctx, []string{"b", "a"}, 2, func(ctx context.Context, title string) (string, error) {
			n, err := db.Table("posts").Count(ctx)
			return fmt.Sprintf("%s%d", title, n), err
		})
		if err != nil || !slices.Equal(titles, []string{"b2", "a2"}) {
			t.Errorf("Map returned %q, %v, want each item's result in the items' order, read in the transaction", titles, err)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.Table("posts").Count(conn.Context(t.Context())); n != 2 || err != nil {
		t.Errorf("after the commit, %d posts, %v, want 2", n, err)
	}
}

func TestMapLimitsHowManyRunAtOnceAndKeepsTheOrder(t *testing.T) {
	var running, most atomic.Int32
	pages := []int{1, 2, 3, 4, 5, 6, 7}

	got, err := task.Map(t.Context(), pages, 3, func(ctx context.Context, page int) (string, error) {
		now := running.Add(1)
		defer running.Add(-1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		// Later pages finish first, so the results come back out of order.
		time.Sleep(time.Duration(8-page) * time.Millisecond)

		return fmt.Sprintf("page %d", page), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"page 1", "page 2", "page 3", "page 4", "page 5", "page 6", "page 7"}
	if !slices.Equal(got, want) {
		t.Errorf("Map returned %q, want the results in the order of the items", got)
	}
	if most.Load() != 3 {
		t.Errorf("at most %d calls ran at once, want 3", most.Load())
	}
}

// Page 1's worker may not have called fn yet when page 2 fails, so only
// the pages after the first two are sure not to start.
func TestMapStopsStartingCallsAtTheFirstError(t *testing.T) {
	limited := errors.New("the API answered 429")
	var later atomic.Int32

	got, err := task.Map(t.Context(), []int{1, 2, 3, 4, 5, 6}, 2, func(ctx context.Context, page int) (int, error) {
		if page > 2 {
			later.Add(1)
		}
		if page == 2 {
			return 0, limited
		}
		<-ctx.Done()

		return 0, ctx.Err()
	})
	if err != limited || got != nil {
		t.Errorf("Map returned %v, %v, want the failing call's error and no results", got, err)
	}
	if n := later.Load(); n != 0 {
		t.Errorf("%d calls started after the error, want none", n)
	}
}

func TestMapReportsTheCallersCancellation(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	left := errors.New("the visitor left")

	_, err := task.Map(ctx, []int{1, 2, 3}, 1, func(ctx context.Context, page int) (int, error) {
		cancel(left)
		return page, nil
	})
	if !errors.Is(err, left) || !errors.Is(err, context.Canceled) {
		t.Errorf("Map returned %v, want the caller's error and cause rather than partial results", err)
	}
}
