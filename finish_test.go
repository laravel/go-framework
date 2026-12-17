package laravel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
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

func TestOnFinishWaitsForAHandlerStillRunningPastItsTimeout(t *testing.T) {
	type flush struct {
		rows []string
		err  error
	}
	resume := make(chan struct{})
	flushed := make(chan flush, 2)
	refused := make(chan any, 1)

	app, err := laravel.New(laravel.Options{
		Config: laraveltest.Config(),
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/import", func(r *web.Request) *web.Response {
				defer func() {
					if v := recover(); v != nil {
						refused <- v
					}
				}()

				// A bulk import buffers its rows and flushes them once.
				var rows []string
				buffer := func(row string) {
					rows = append(rows, row)
					laravel.OnFinishFor(r, "rows", func(ctx context.Context) error {
						flushed <- flush{slices.Clone(rows), ctx.Err()}

						return nil
					})
				}

				buffer("before the timeout")
				<-r.Done()
				<-resume
				buffer("after the timeout")

				return web.NoContent()
			}).Timeout(10 * time.Millisecond)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	// The kernel answers without waiting for the handler.
	res := httptest.NewRecorder()
	app.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/import", nil))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("got status %d, want 503", res.Code)
	}
	select {
	case got := <-flushed:
		t.Errorf("flushed %q while the handler was still running", got.rows)
	default:
	}

	close(resume)
	select {
	case got := <-flushed:
		if want := []string{"before the timeout", "after the timeout"}; !slices.Equal(got.rows, want) {
			t.Errorf("flushed %q once the handler returned, want %q", got.rows, want)
		}
		if got.err != nil {
			t.Errorf("the flush's context ended with %v, want it live", got.err)
		}
	case v := <-refused:
		t.Fatalf("the handler couldn't buffer a row after its timeout: %v", v)
	case <-time.After(5 * time.Second):
		t.Fatal("the rows weren't flushed once the handler returned")
	}
}

func TestAFinishCallbackOfAHandlerPastItsTimeoutWritesToTheDatabase(t *testing.T) {
	urls := map[string]string{
		"sqlite":   "sqlite:" + filepath.Join(t.TempDir(), "imports.sqlite"),
		"postgres": os.Getenv("LARAVEL_TEST_POSTGRES_URL"),
		"mysql":    os.Getenv("LARAVEL_TEST_MYSQL_URL"),
	}
	for name, url := range urls {
		t.Run(name, func(t *testing.T) {
			if url == "" {
				t.Skip("no database URL is set")
			}

			release := make(chan struct{})
			inserted := make(chan error, 1)
			cfg := laraveltest.Config()
			cfg.Database.URL = url
			client := laraveltest.New(t, laravel.Options{
				Config:  cfg,
				Drivers: []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
				Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
					route.Get("/import", func(r *web.Request) *web.Response {
						// The handler registers the callback once the
						// visitor has the 503.
						<-release
						laravel.OnFinish(r, func(ctx context.Context) error {
							_, err := db.Exec(ctx, "insert into late_imports (body) values (?)", "after the timeout")
							inserted <- err

							return err
						})

						return web.NoContent()
					}).Timeout(10 * time.Millisecond)
				}},
			})
			ctx := client.Context()
			for _, statement := range []string{"drop table if exists late_imports", "create table late_imports (body varchar(32) not null)"} {
				if _, err := db.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _, _ = db.Exec(context.WithoutCancel(ctx), "drop table late_imports") })

			client.Get("/api/import").AssertStatus(http.StatusServiceUnavailable)
			close(release)
			select {
			case err := <-inserted:
				if err != nil {
					t.Fatalf("the finish callback's insert failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the finish callback didn't run once the handler returned")
			}
			client.AssertDatabaseHas("late_imports", db.Values{"body": "after the timeout"})
		})
	}
}

func TestALateFinishCallbackTakesTurnsWithTheTestInItsTransaction(t *testing.T) {
	release := make(chan struct{})
	opened := make(chan struct{})
	finished := make(chan error, 1)
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(t.TempDir(), "turns.sqlite")
	client := laraveltest.New(t, laravel.Options{
		Config:  cfg,
		Drivers: []db.Driver{sqlite.Driver},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/import", func(r *web.Request) *web.Response {
				laravel.OnFinish(r, func(ctx context.Context) error {
					err := db.Transaction(ctx, func(ctx context.Context) error {
						close(opened)
						// Stay open long enough for the test's query to
						// arrive meanwhile.
						time.Sleep(50 * time.Millisecond)
						_, err := db.Exec(ctx, "select 1")

						return err
					})
					finished <- err

					return err
				})
				<-release

				return web.NoContent()
			}).Timeout(10 * time.Millisecond)
		}},
	}, laraveltest.RefreshDatabase)

	client.Get("/api/import").AssertStatus(http.StatusServiceUnavailable)
	close(release)
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the finish callback didn't run once the handler returned")
	}
	if _, err := db.Exec(client.Context(), "select 1"); err != nil {
		t.Errorf("the test's query failed while the callback's transaction was open: %v", err)
	}
	if err := <-finished; err != nil {
		t.Errorf("the finish callback failed: %v", err)
	}
}

func TestATestRequestDoesNotWaitForAHandlerPastItsTimeout(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	cfg := laraveltest.Config()
	cfg.Server.ShutdownTimeout = 2 * time.Second
	client := laraveltest.New(t, laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/report", func(r *web.Request) *web.Response {
				laravel.OnFinish(r, func(context.Context) error {
					close(finished)

					return nil
				})
				<-release

				return web.NoContent()
			}).Timeout(10 * time.Millisecond)
		}},
	})

	// The test releases the handler only once it has the response.
	client.Get("/api/report").AssertStatus(http.StatusServiceUnavailable)
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the finish callbacks didn't run once the handler returned")
	}
}

// outlive serves a request whose handler calls start and is still running at
// its timeout. The function it returns lets the handler return, runs the
// background work that kernel then starts, and returns what it panicked with.
func outlive(t *testing.T, kernel *web.Kernel, start func(r *web.Request)) (end func() any) {
	t.Helper()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	works := make(chan func() any, 1)
	kernel.Handler = web.Handler(func(r *web.Request) *web.Response {
		start(r)
		<-release

		return web.NoContent()
	}).Within(10*time.Millisecond, errors.New("too slow"))
	kernel.Background = func(ctx context.Context, work func(ctx context.Context)) {
		works <- func() (panicked any) {
			defer func() { panicked = recover() }()
			work(ctx)

			return nil
		}
	}

	res := httptest.NewRecorder()
	kernel.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/", nil))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("got status %d, want 503", res.Code)
	}

	return func() any {
		t.Helper()
		unblock()
		select {
		case work := <-works:
			return work()
		case <-time.After(5 * time.Second):
			t.Fatal("the kernel started no work once the handler returned")

			return nil
		}
	}
}

func TestAKernelStartsTheFinishCallbacksOfAHandlerPastItsTimeoutWithALiveContext(t *testing.T) {
	var ran []error
	end := outlive(t, &web.Kernel{}, func(r *web.Request) {
		laravel.OnFinish(r, func(ctx context.Context) error {
			ran = append(ran, ctx.Err())

			return nil
		})
	})
	if end(); !slices.Equal(ran, []error{nil}) {
		t.Errorf("the finish callback ran with the context errors %v, want it to run once with none", ran)
	}
}

func TestOnlyTheCleanupOfAHandlerPastItsTimeoutWaitsForIt(t *testing.T) {
	var events []string
	kernel := &web.Kernel{Errors: web.Errors{Render: func(r *web.Request, err error) *web.Response {
		// As web.DiskFile does with the file it sends.
		r.AfterResponse(func() { events = append(events, "close the error page") })

		return web.HTML("<h1>Back soon</h1>").WithStatus(web.StatusOf(err))
	}}}
	end := outlive(t, kernel, func(r *web.Request) {
		r.AfterResponse(func() { events = append(events, "remove the upload") })
		laravel.OnFinish(r, func(context.Context) error {
			events = append(events, "store the upload")

			return nil
		})
	})
	if want := []string{"close the error page"}; !slices.Equal(events, want) {
		t.Errorf("ran %q while the handler was still running, want %q", events, want)
	}
	end()
	if want := []string{"close the error page", "store the upload", "remove the upload"}; !slices.Equal(events, want) {
		t.Errorf("ran %q once the handler returned, want %q", events, want)
	}
}

func TestAPanicInAnErrorReportDoesNotSkipTheCleanup(t *testing.T) {
	lost := errors.New("the rows are lost")
	kernel := func() *web.Kernel {
		return &web.Kernel{Errors: web.Errors{Report: func(_ context.Context, err error) {
			if errors.Is(err, lost) {
				panic("the tracker is down")
			}
		}}}
	}
	var cleaned bool
	start := func(r *web.Request) {
		r.AfterResponse(func() { cleaned = true })
		laravel.OnFinish(r, func(context.Context) error { return lost })
	}

	t.Run("in time", func(t *testing.T) {
		cleaned = false
		k := kernel()
		k.Handler = func(r *web.Request) *web.Response {
			start(r)

			return web.NoContent()
		}
		func() {
			// The server recovers a panic in the kernel.
			defer func() {
				if got := recover(); got != "the tracker is down" {
					t.Errorf("the kernel panicked with %v, want the report's panic", got)
				}
			}()
			k.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		if !cleaned {
			t.Error("the request's cleanup didn't run")
		}
	})

	t.Run("past the timeout", func(t *testing.T) {
		cleaned = false
		if panicked := outlive(t, kernel(), start)(); panicked != nil {
			t.Errorf("the background work panicked with %v, which ends the process", panicked)
		}
		if !cleaned {
			t.Error("the handler's cleanup didn't run")
		}
	})
}

func TestALateCleanupThatPanicsDoesNotEndTheProcess(t *testing.T) {
	for _, test := range []struct {
		value  any
		logged bool
	}{{http.ErrAbortHandler, false}, {"the disk is gone", true}} {
		t.Run(fmt.Sprint(test.value), func(t *testing.T) {
			var logs bytes.Buffer
			kernel := &web.Kernel{Logger: slog.New(slog.NewTextHandler(&logs, nil))}
			end := outlive(t, kernel, func(r *web.Request) {
				r.AfterResponse(func() { panic(test.value) })
			})
			if panicked := end(); panicked != nil {
				t.Errorf("the background work panicked with %v, which ends the process", panicked)
			}
			if logged := strings.Contains(logs.String(), fmt.Sprintf("panic: %v", test.value)); logged != test.logged {
				t.Errorf("logged the panic = %t, want %t:\n%s", logged, test.logged, logs.String())
			}
		})
	}
}

func TestAHandlerThatExitsItsGoroutineStillRunsItsFinishCallbacks(t *testing.T) {
	// t.FailNow, and so testify's require, exits a handler's goroutine.
	for _, name := range []string{"before its timeout", "past its timeout"} {
		t.Run(name, func(t *testing.T) {
			events := make(chan string, 2)
			kernel := &web.Kernel{Handler: web.Handler(func(r *web.Request) *web.Response {
				r.AfterResponse(func() { events <- "cleanup" })
				laravel.OnFinish(r, func(context.Context) error {
					events <- "callback"

					return nil
				})
				if name == "past its timeout" {
					<-r.Done()
				}
				runtime.Goexit()

				return nil
			}).Within(10*time.Millisecond, errors.New("too slow"))}

			res := httptest.NewRecorder()
			kernel.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/", nil))
			if res.Code != http.StatusServiceUnavailable {
				t.Errorf("got status %d, want 503", res.Code)
			}
			for _, want := range []string{"callback", "cleanup"} {
				select {
				case got := <-events:
					if got != want {
						t.Errorf("ran the %s, want the %s", got, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("the %s didn't run", want)
				}
			}
		})
	}
}

func TestATimeoutInsideATimeoutKeepsEachHandlersCleanup(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	recorded := func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(events)
	}
	releaseInner, releaseOuter := make(chan struct{}), make(chan struct{})
	answered := make(chan struct{})
	works := make(chan func(), 2)
	inner := web.Handler(func(r *web.Request) *web.Response {
		r.AfterResponse(func() { record("inner cleanup") })
		laravel.OnFinish(r, func(context.Context) error {
			record("callback")

			return nil
		})
		<-releaseInner

		return web.NoContent()
	}).Within(10*time.Millisecond, errors.New("inner too slow"))
	kernel := &web.Kernel{
		Handler: web.Handler(func(r *web.Request) *web.Response {
			r.AfterResponse(func() { record("outer cleanup") })
			res := inner.Respond(r)
			close(answered)
			<-releaseOuter

			return res
		}).Within(20*time.Millisecond, errors.New("outer too slow")),
		Background: func(ctx context.Context, work func(ctx context.Context)) {
			works <- func() { work(ctx) }
		},
	}

	kernel.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	<-answered
	close(releaseOuter)
	(<-works)()
	if got := recorded(); len(got) > 0 {
		t.Errorf("ran %q while the inner handler was still running", got)
	}
	close(releaseInner)
	(<-works)()
	if got, want := recorded(), []string{"callback", "outer cleanup", "inner cleanup"}; !slices.Equal(got, want) {
		t.Errorf("ran %q once both handlers returned, want %q", got, want)
	}
}

func TestCleanupUnderATimeoutRunsInTheOrderItWasRegistered(t *testing.T) {
	var events []string
	record := func(event string) func() { return func() { events = append(events, event) } }
	handler := web.Handler(func(r *web.Request) *web.Response {
		r.AfterResponse(record("handler"))

		return web.Stream(func(w io.Writer) error {
			r.AfterResponse(record("stream"))

			return nil
		})
	}).Within(time.Minute, errors.New("too slow"))
	kernel := &web.Kernel{Handler: func(r *web.Request) *web.Response {
		r.AfterResponse(record("before"))
		res := handler.Respond(r)
		r.AfterResponse(record("after"))

		return res
	}}

	kernel.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if want := []string{"before", "handler", "after", "stream"}; !slices.Equal(events, want) {
		t.Errorf("cleaned up in the order %q, want %q", events, want)
	}
}

func TestAfterResponseCleanupOfARequestPastItsTimeoutWaitsForItsFinishCallbacks(t *testing.T) {
	resume := make(chan struct{})
	opened := make(chan error, 1)
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/avatar", func(r *web.Request) *web.Response {
				var form struct {
					Avatar *web.Upload `json:"avatar"`
				}
				if err := r.BindInto(&form); err != nil {
					return web.Fail(err)
				}
				// The upload is stored once the request finishes.
				laravel.OnFinish(r, func(ctx context.Context) error {
					file, err := form.Avatar.Open()
					if err == nil {
						file.Close()
					}
					opened <- err

					return err
				})
				<-resume

				return web.NoContent()
			}).Timeout(100 * time.Millisecond)
		}},
	})

	client.Upload("/api/avatar", nil, webtest.File{Field: "avatar", Name: "me.png", Content: []byte("avatar")}).AssertStatus(http.StatusServiceUnavailable)
	close(resume)
	select {
	case err := <-opened:
		if err != nil {
			t.Errorf("the finish callback couldn't open the upload: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the finish callback didn't run")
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
