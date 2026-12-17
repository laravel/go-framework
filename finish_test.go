package laravel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/web"
)

type finishTeamKey struct{}

type finishKeyA string
type finishKeyB string

func TestOnFinishRunsBeforeHTTPResponseAndReportsErrorsInRequestContext(t *testing.T) {
	var mu sync.Mutex
	var steps []string
	record := func(step string) {
		mu.Lock()
		steps = append(steps, step)
		mu.Unlock()
	}

	var logs lockedBuffer
	var reported []string
	var reportedMu sync.Mutex

	identify := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		ctx := log.With(r, "tenant", "acme")
		ctx = context.WithValue(ctx, finishTeamKey{}, "core")

		return next(r.WithContext(ctx))
	})

	app, err := laravel.New(laravel.Options{
		Config: laraveltest.Config(),
		Logger: slog.New(web.LogHandler(slog.NewTextHandler(&logs, nil))),
		Errors: web.Errors{Report: func(ctx context.Context, err error) {
			reportedMu.Lock()
			defer reportedMu.Unlock()
			tenant, _ := log.Value(ctx, "tenant")
			team, _ := ctx.Value(finishTeamKey{}).(string)
			reported = append(reported, fmt.Sprintf("%s:%s:%s", tenant, team, err.Error()))
		}},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Middleware(identify).Get("/ok", func(r *web.Request) *web.Response {
				laravel.OnFinish(r, func(ctx context.Context) error {
					tenant, _ := log.Value(ctx, "tenant")
					team, _ := ctx.Value(finishTeamKey{}).(string)
					record(fmt.Sprintf("first:%s:%s", tenant, team))

					return errors.New("first flush failed")
				})
				laravel.OnFinish(r, func(ctx context.Context) error {
					record("second")
					panic("second exploded")
				})
				laravel.OnFinish(r, func(ctx context.Context) error {
					record("third")

					return nil
				})
				r.AfterResponse(func() {
					record("after-response")
				})

				return web.Text("hello")
			})

			route.Middleware(identify).Get("/fail", func(r *web.Request) *web.Response {
				laravel.OnFinish(r, func(ctx context.Context) error {
					record("on-fail")

					return nil
				})

				return web.Abort(http.StatusBadRequest)
			})
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	server := httptest.NewServer(app)
	defer server.Close()

	res, err := http.Get(server.URL + "/api/ok")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || string(body) != "hello" {
		t.Fatalf("got %d %q, want 200 \"hello\"", res.StatusCode, string(body))
	}

	// All three OnFinish callbacks must have completed before the client received the response.
	mu.Lock()
	gotBefore := slices.Clone(steps)
	mu.Unlock()
	wantPrefix := []string{"first:acme:core", "second", "third"}
	if len(gotBefore) < len(wantPrefix) || !slices.Equal(gotBefore[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("steps visible when response arrived = %v, want prefix %v", gotBefore, wantPrefix)
	}

	failRes, err := http.Get(server.URL + "/api/fail")
	if err != nil {
		t.Fatal(err)
	}
	failRes.Body.Close()
	if failRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400", failRes.StatusCode)
	}
	mu.Lock()
	hasOnFail := slices.Contains(steps, "on-fail")
	mu.Unlock()
	if !hasOnFail {
		t.Errorf("OnFinish did not run when handler returned 400; steps = %v", steps)
	}

	reportedMu.Lock()
	gotReported := slices.Clone(reported)
	reportedMu.Unlock()
	wantReported := []string{"acme:core:first flush failed", "acme:core:panic: second exploded"}
	if !slices.Equal(gotReported, wantReported) {
		t.Errorf("reported = %v, want %v", gotReported, wantReported)
	}
	if !strings.Contains(logs.String(), "tenant=acme") || !strings.Contains(logs.String(), "method=GET") {
		t.Errorf("expected error log to carry request method and tenant:\n%s", logs.String())
	}
}

func TestOnFinishForDeduplicatesInPlaceAndAllowsReregistrationDuringDrain(t *testing.T) {
	var ran []string

	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/dedup", func(r *web.Request) *web.Response {
				laravel.OnFinishFor(r, "flush", func(ctx context.Context) error {
					ran = append(ran, "flush-v1")

					return nil
				})
				laravel.OnFinish(r, func(ctx context.Context) error {
					ran = append(ran, "middle")

					return nil
				})
				laravel.OnFinishFor(r, finishKeyA("shared"), func(ctx context.Context) error {
					ran = append(ran, "typeA")

					return nil
				})
				laravel.OnFinishFor(r, finishKeyB("shared"), func(ctx context.Context) error {
					ran = append(ran, "typeB")

					return nil
				})
				// Replaces "flush" in place, keeping its first FIFO slot.
				laravel.OnFinishFor(r, "flush", func(ctx context.Context) error {
					ran = append(ran, "flush-v2")
					// Re-registering during drain schedules a second pass.
					laravel.OnFinishFor(ctx, "flush", func(ctx context.Context) error {
						ran = append(ran, "flush-v3")

						return nil
					})

					return nil
				})

				return web.NoContent()
			})
		}},
	})

	client.Get("/api/dedup").AssertNoContent()

	want := []string{"flush-v2", "middle", "typeA", "typeB", "flush-v3"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran = %v, want %v", ran, want)
	}
}

func TestOnFinishSurvivesRouteTimeoutCancelAndRunsOutsideTransactions(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "finish.sqlite")

	var callbackErr error
	var inTx bool
	var rowCount int

	client := laraveltest.New(t, laravel.Options{
		Config:  cfg,
		Drivers: []db.Driver{sqlite.Driver},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/tx", func(r *web.Request) *web.Response {
				err := db.Transaction(r, func(txCtx context.Context) error {
					if _, err := db.Exec(txCtx, "insert into notes (body) values (?)", "inside"); err != nil {
						return err
					}
					laravel.OnFinish(txCtx, func(ctx context.Context) error {
						inTx = db.InTransaction(ctx)
						if ctx.Err() != nil {
							callbackErr = ctx.Err()
							return ctx.Err()
						}
						if _, err := db.Exec(ctx, "insert into notes (body) values (?)", "from-finish"); err != nil {
							callbackErr = err
							return err
						}
						count, err := db.Table("notes").Count(ctx)
						rowCount = count
						callbackErr = err
						return err
					})

					return nil
				})
				if err != nil {
					return web.Fail(err)
				}

				return web.NoContent()
			}).Timeout(5 * time.Second)

			route.Get("/rollback", func(r *web.Request) *web.Response {
				_ = db.Transaction(r, func(txCtx context.Context) error {
					if err := db.AfterCommit(txCtx, func(ctx context.Context) error {
						laravel.OnFinishFor(ctx, "should-not-run", func(ctx context.Context) error {
							_, err := db.Exec(ctx, "insert into notes (body) values (?)", "leaked")
							return err
						})
						return nil
					}); err != nil {
						return err
					}

					return errors.New("abort transaction")
				})

				return web.NoContent()
			})
		}},
	})

	if _, err := db.Exec(client.Context(), "create table notes (id integer primary key, body text not null)"); err != nil {
		t.Fatal(err)
	}

	client.Get("/api/tx").AssertNoContent()
	if callbackErr != nil {
		t.Fatalf("finish callback failed: %v", callbackErr)
	}
	if inTx {
		t.Error("db.InTransaction(ctx) = true inside OnFinish callback, want false")
	}
	if rowCount != 2 {
		t.Errorf("rowCount = %d, want 2", rowCount)
	}

	client.Get("/api/rollback").AssertNoContent()
	count, err := db.Table("notes").Count(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("count after rolled-back AfterCommit + OnFinishFor = %d, want 2", count)
	}
}

func TestOnFinishInStreamedResponseRunsHandlerBeforeFirstChunkAndProducerAfter(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}

	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/stream", func(r *web.Request) *web.Response {
				laravel.OnFinish(r, func(ctx context.Context) error {
					record("handler-finish")

					return nil
				})
				r.AfterResponse(func() {
					record("after-response")
				})

				return web.Stream(func(w io.Writer) error {
					record("stream-write")
					laravel.OnFinish(r, func(ctx context.Context) error {
						record("producer-finish")

						return nil
					})
					_, err := io.WriteString(w, "chunk")

					return err
				})
			})
		}},
	})

	client.Get("/api/stream").AssertOK().AssertSee("chunk")

	want := []string{"handler-finish", "stream-write", "producer-finish", "after-response"}
	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

type onFinishCommand struct {
	events *[]string
	mu     *sync.Mutex
	fail   bool
}

func (c *onFinishCommand) Name() string        { return "finish:test" }
func (c *onFinishCommand) Description() string { return "Test command finish callbacks" }
func (c *onFinishCommand) Isolation([]string) console.Isolation {
	return console.Isolation{Always: true, ExpiresAfter: time.Minute}
}

func (c *onFinishCommand) Run(ctx context.Context, _ *console.Console) error {
	record := func(s string) {
		c.mu.Lock()
		*c.events = append(*c.events, s)
		c.mu.Unlock()
	}
	laravel.OnFinish(ctx, func(ctx context.Context) error {
		// Lock must still be held while finish callbacks run.
		locked, err := cache.Lock("framework/command:11:finish:test", time.Minute).Acquire(ctx)
		if err != nil {
			return err
		}
		if locked {
			record("lock-was-free")
		} else {
			record("lock-held")
		}
		laravel.Background(ctx, func(ctx context.Context) error {
			record("bg-from-finish")

			return nil
		})

		return errors.New("callback error should not alter exit code")
	})
	if c.fail {
		return console.Exit(7)
	}

	return nil
}

func TestOnFinishInCommandPreservesExitCodeHoldsIsolationLockAndWaitsForBackground(t *testing.T) {
	var mu sync.Mutex
	var events []string
	cmd := &onFinishCommand{events: &events, mu: &mu, fail: true}

	client := laraveltest.New(t, laravel.Options{
		Commands: []laravel.Command{cmd},
	})

	client.Command("finish:test").AssertExitCode(7)

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	want := []string{"lock-held", "bg-from-finish"}
	if !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

type finishJob struct {
	Key  string
	Step string
	Fail bool
}

func (j finishJob) Handle(ctx context.Context) error {
	laravel.OnFinish(ctx, func(ctx context.Context) error {
		note(j.Key, j.Step+":finish")

		return nil
	})
	note(j.Key, j.Step+":handle")
	if j.Fail {
		return errors.New("job failed")
	}

	return nil
}

func (j finishJob) Failed(ctx context.Context, _ error) error {
	laravel.OnFinish(ctx, func(ctx context.Context) error {
		note(j.Key, j.Step+":failed-hook-finish")

		return nil
	})
	note(j.Key, j.Step+":failed-hook")

	return nil
}

func TestOnFinishInQueuedJobsRunsBeforeChainAndJobProcessed(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "queue.sqlite")
	conn, err := db.Open(db.Config{URL: cfg.Database.URL}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	useQueueTables(t, cfg, conn)

	key := noteKey(t)
	options := queueOptions(cfg)
	options.Jobs = append(slices.Clone(options.Jobs), finishJob{})
	options.Listeners = []laravel.Listener{
		laravel.Listen(func(ctx context.Context, e queue.JobProcessed) error {
			note(key, "processed:"+e.Outcome.String())
			laravel.OnFinish(ctx, func(ctx context.Context) error {
				note(key, "processed-listener:finish")

				return nil
			})

			return nil
		}),
	}
	client := laraveltest.New(t, options)

	if _, err := queue.NewChain(
		finishJob{Key: key, Step: "first"},
		finishJob{Key: key, Step: "second", Fail: true},
	).Dispatch(client.Context()); err != nil {
		t.Fatal(err)
	}

	client.Command("queue:work --stop-when-empty").AssertSuccessful()

	// Also verify DispatchSync runs finish callbacks before returning.
	if err := queue.DispatchSync(client.Context(), finishJob{Key: key, Step: "sync"}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"first:handle",
		"first:finish",
		"processed:succeeded",
		"processed-listener:finish",
		"second:handle",
		"second:finish",
		"second:failed-hook",
		"second:failed-hook-finish",
		"processed:failed",
		"processed-listener:finish",
		"sync:handle",
		"sync:finish",
	}
	if got := noted(key); !slices.Equal(got, want) {
		t.Errorf("job sequence = %v, want %v", got, want)
	}
}

// bufferAddition adds one to the counter when ctx's unit of work finishes,
// once from ctx and once from a transaction that the unit begins, as code
// that buffers its writes does.
func bufferAddition(ctx context.Context, key string) error {
	flush := func(ctx context.Context) error {
		_, err := db.Exec(ctx, "update apptest_finish_counters set n = n + 1 where id = 1")
		if err != nil {
			note(key, err.Error())
		}

		return err
	}
	laravel.OnFinish(ctx, flush)

	return db.Transaction(ctx, func(ctx context.Context) error {
		laravel.OnFinish(ctx, flush)

		return nil
	})
}

type finishCounterJob struct{ Key string }

func (j finishCounterJob) Handle(ctx context.Context) error {
	return bufferAddition(ctx, j.Key)
}

type finishCounterCommand struct{}

func (*finishCounterCommand) Name() string        { return "finish:counter" }
func (*finishCounterCommand) Description() string { return "Add to the counter on finish" }

func (*finishCounterCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "KEY", Required: true}}
}

func (*finishCounterCommand) Run(ctx context.Context, c *console.Console) error {
	return bufferAddition(ctx, c.Args[0])
}

func TestOnFinishInAUnitThatBeginsInATransactionRunsInThatTransaction(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		for _, statement := range []string{
			"drop table if exists apptest_finish_counters",
			"create table apptest_finish_counters (id integer primary key, n integer not null)",
			"insert into apptest_finish_counters (id, n) values (1, 0)",
		} {
			if _, err := conn.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		app, err := laravel.New(laravel.Options{
			Config:   cfg,
			Drivers:  databaseDrivers,
			Jobs:     []any{finishCounterJob{}},
			Commands: []laravel.Command{&finishCounterCommand{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Close() })
		counter := func(t *testing.T) int {
			t.Helper()
			n, err := conn.SelectOne[int](t.Context(), "select n from apptest_finish_counters where id = 1")
			if err != nil {
				t.Fatal(err)
			}

			return n
		}

		for _, unit := range []struct {
			name string
			run  func(ctx context.Context, key string) error
		}{
			{"a job that DispatchSync runs", func(ctx context.Context, key string) error {
				return queue.DispatchSync(ctx, finishCounterJob{Key: key})
			}},
			{"a job that DispatchSync runs in a nested transaction", func(ctx context.Context, key string) error {
				return db.Transaction(ctx, func(ctx context.Context) error {
					return queue.DispatchSync(ctx, finishCounterJob{Key: key})
				})
			}},
			{"a command that App.Call runs", func(ctx context.Context, key string) error {
				return app.Call(ctx, console.New(nil, io.Discard, io.Discard), "finish:counter", key)
			}},
		} {
			t.Run(unit.name, func(t *testing.T) {
				key := noteKey(t)
				// Outside the transaction, the additions would wait on the
				// lock that the transaction holds for as long as ctx lasts.
				ctx, cancel := context.WithTimeout(app.Context(t.Context()), 2*time.Second)
				defer cancel()
				errRolledBack := errors.New("rolled back")
				transaction := func(outcome error) error {
					return db.Transaction(ctx, func(ctx context.Context) error {
						if _, err := db.Exec(ctx, "update apptest_finish_counters set n = n + 1 where id = 1"); err != nil {
							return err
						}
						if err := unit.run(ctx, key); err != nil {
							return err
						}

						return outcome
					})
				}

				before := counter(t)
				if err := transaction(nil); err != nil {
					t.Fatalf("the transaction returned %v, want nil; the finish callbacks noted %q", err, noted(key))
				}
				if got := counter(t); got != before+3 || len(noted(key)) > 0 {
					t.Fatalf("after the commit, the counter is %d, want %d; the finish callbacks noted %q", got, before+3, noted(key))
				}

				// The additions roll back with the transaction, as the
				// unit's other writes do.
				if err := transaction(errRolledBack); !errors.Is(err, errRolledBack) {
					t.Fatalf("the transaction returned %v, want %v", err, errRolledBack)
				}
				if got := counter(t); got != before+3 || len(noted(key)) > 0 {
					t.Errorf("after the rollback, the counter is %d, want %d; the finish callbacks noted %q", got, before+3, noted(key))
				}
			})
		}
	})
}

func TestOnFinishInScheduledTaskRunsBeforeOverlapReleaseAndTaskFinished(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}

	inFinish := make(chan struct{})
	releaseFinish := make(chan struct{})
	var runs atomic.Int32

	client := laraveltest.New(t, laravel.Options{
		Schedule: func(ctx context.Context, sch *schedule.Schedule) {
			sch.Call("flush-task", func(ctx context.Context) error {
				n := runs.Add(1)
				laravel.OnFinish(ctx, func(ctx context.Context) error {
					record("task-finish")
					if n == 1 {
						close(inFinish)
						<-releaseFinish
					}

					return nil
				})
				record("task-body")

				return nil
			}).EveryMinute().WithoutOverlapping()
		},
		Listeners: []laravel.Listener{
			laravel.Listen(func(ctx context.Context, e schedule.TaskSkipped) error {
				record("event-skipped")

				return nil
			}),
			laravel.Listen(func(ctx context.Context, e schedule.TaskFinished) error {
				record("event-finished")
				laravel.OnFinish(ctx, func(ctx context.Context) error {
					record("listener-finish")

					return nil
				})

				return nil
			}),
		},
	})

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		client.Command("schedule:run").AssertSuccessful()
	}()

	<-inFinish
	// While the first task's finish callback is running, the overlap lock must
	// still block a second schedule:run.
	client.Command("schedule:run").AssertSuccessful()
	close(releaseFinish)
	<-firstDone

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	want := []string{"task-body", "task-finish", "event-skipped", "event-finished", "listener-finish"}
	if !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestOnFinishInTicksAndBackgroundWork(t *testing.T) {
	var tickRan atomic.Bool
	var bgDone = make(chan string, 1)
	var onceCalls atomic.Int64
	memo := laravel.Once(func(ctx context.Context) (int64, error) {
		return onceCalls.Add(1), nil
	})

	client := laraveltest.New(t, laravel.Options{
		Ticks: []laravel.Tick{{
			Name:  "sample-tick",
			Every: time.Minute,
			Run: func(ctx context.Context) error {
				laravel.OnFinish(ctx, func(ctx context.Context) error {
					tickRan.Store(true)

					return nil
				})

				return nil
			},
		}},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/bg", func(r *web.Request) *web.Response {
				v1, _ := memo(r)
				r.Background(func(ctx context.Context) error {
					v2, _ := memo(ctx)
					laravel.OnFinish(ctx, func(ctx context.Context) error {
						bgDone <- fmt.Sprintf("bg-finish:%d:%d", v1, v2)

						return nil
					})

					return nil
				})

				return web.NoContent()
			})
		}},
	})

	if err := client.Tick("sample-tick"); err != nil {
		t.Fatal(err)
	}
	if !tickRan.Load() {
		t.Error("OnFinish did not run before client.Tick returned")
	}

	client.Get("/api/bg").AssertNoContent()
	select {
	case got := <-bgDone:
		if got != "bg-finish:1:1" {
			t.Errorf("background finish = %q, want %q", got, "bg-finish:1:1")
		}
	default:
		t.Error("background OnFinish did not run before test request finished waiting")
	}
}

func TestOnFinishInClientContextDrainsOnTestCleanup(t *testing.T) {
	var ran atomic.Bool
	var ctxErr error

	t.Run("subtest", func(t *testing.T) {
		client := laraveltest.New(t, laravel.Options{})
		laravel.OnFinish(client.Context(), func(ctx context.Context) error {
			ctxErr = ctx.Err()
			ran.Store(true)

			return nil
		})
		if ran.Load() {
			t.Fatal("OnFinish ran before test cleanup")
		}
	})

	if !ran.Load() {
		t.Error("OnFinish on client.Context() did not drain in t.Cleanup")
	}
	if ctxErr != nil {
		t.Errorf("OnFinish in t.Cleanup saw canceled ctx: %v", ctxErr)
	}
}

func TestOnFinishPanicsOnInvalidUsage(t *testing.T) {
	assertPanicsWith := func(name, substr string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Errorf("%s did not panic, want panic containing %q", name, substr)
				return
			}
			if !strings.Contains(fmt.Sprint(r), substr) {
				t.Errorf("%s panicked with %q, want %q", name, r, substr)
			}
		}()
		fn()
	}

	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/done", func(r *web.Request) *web.Response {
				return web.NoContent()
			})
		}},
	})

	// 1. Missing application scope.
	assertPanicsWith("missing scope", "laravel.OnFinish", func() {
		laravel.OnFinish(context.Background(), func(context.Context) error { return nil })
	})
	assertPanicsWith("missing scope keyed", "laravel.OnFinishFor", func() {
		laravel.OnFinishFor(context.Background(), "k", func(context.Context) error { return nil })
	})

	// 2. Nil callback.
	assertPanicsWith("nil callback", "laravel.OnFinish", func() {
		laravel.OnFinish(client.Context(), nil)
	})

	// 3. Unowned app.Context().
	app, err := laravel.New(laravel.Options{Config: laraveltest.Config()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	unowned := app.Context(context.Background())
	assertPanicsWith("unowned app.Context", "app.Context()", func() {
		laravel.OnFinish(unowned, func(context.Context) error { return nil })
	})

	// 4. Late registration after HTTP request has already finished.
	var capturedCtx context.Context
	lateClient := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/capture", func(r *web.Request) *web.Response {
				capturedCtx = r.Context()

				return web.NoContent()
			})
		}},
	})
	lateClient.Get("/api/capture").AssertNoContent()
	assertPanicsWith("late registration", "already finished", func() {
		laravel.OnFinish(capturedCtx, func(context.Context) error { return nil })
	})
}
