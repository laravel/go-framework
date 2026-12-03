package laravel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// lockedBuffer is a log that background goroutines may write to while the
// test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func backgroundApp(t *testing.T, routes func(route *routing.Router, _ *config.Config), change func(options *Options)) (*App, *lockedBuffer) {
	t.Helper()

	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.App.Env = config.Testing
	cfg.Server.ShutdownTimeout = 2 * time.Second
	logs := &lockedBuffer{}
	options := Options{Config: cfg, Routes: Routes{API: routes}, Logger: slog.New(web.LogHandler(slog.NewTextHandler(logs, nil)))}
	if change != nil {
		change(&options)
	}
	app, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })

	return app, logs
}

func TestRequestBackgroundWorkOutlivesTheResponse(t *testing.T) {
	release := make(chan struct{})
	type seen struct {
		id       string
		canceled error
	}
	ran := make(chan seen, 1)
	reported := make(chan seen, 1)

	app, logs := backgroundApp(t, func(route *routing.Router, _ *config.Config) {
		route.Post("/orders", func(r *web.Request) *web.Response {
			r.Background(func(ctx context.Context) error {
				<-release
				ran <- seen{web.RequestID(ctx), ctx.Err()}

				return errors.New("the webhook answered 502")
			})

			return web.Text("placed")
		})
	}, func(options *Options) {
		options.Errors.Report = func(ctx context.Context, err error) {
			reported <- seen{web.RequestID(ctx), ctx.Err()}
		}
	})

	req := httptest.NewRequest(http.MethodPost, "/api/orders", nil)
	req.Header.Set(web.RequestIDHeader, "order-request")
	res := httptest.NewRecorder()
	app.ServeHTTP(res, req)

	if res.Body.String() != "placed" {
		t.Fatalf("the response was %q before the work finished, want placed", res.Body.String())
	}
	close(release)
	got := <-ran
	if err := app.WaitBackground(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got.id != "order-request" || got.canceled != nil {
		t.Errorf("the work saw the request ID %q and the context error %v, want order-request and none", got.id, got.canceled)
	}
	rep := <-reported
	if rep.id != "order-request" || rep.canceled != nil {
		t.Errorf("Errors.Report saw the request ID %q and the context error %v, want order-request and none", rep.id, rep.canceled)
	}
	if log := logs.String(); !strings.Contains(log, "the webhook answered 502") || !strings.Contains(log, "path=/api/orders") {
		t.Errorf("the work's error wasn't reported with its request:\n%s", log)
	}
}

func TestBackgroundPanicsAreReported(t *testing.T) {
	app, logs := backgroundApp(t, nil, nil)

	Background(app.Context(t.Context()), func(context.Context) error { panic("the export broke") })
	if err := app.WaitBackground(t.Context()); err != nil {
		t.Fatal(err)
	}

	if log := logs.String(); !strings.Contains(log, "panic: the export broke") {
		t.Errorf("the panic wasn't logged:\n%s", log)
	}
}

func TestBackgroundWorkInATransactionStartsAfterTheCommit(t *testing.T) {
	app, _ := backgroundApp(t, nil, func(options *Options) {
		options.Drivers = []db.Driver{sqlite.Driver}
		options.Config.Database.URL = "sqlite::memory:"
	})
	ctx := app.Context(t.Context())
	if _, err := db.Exec(ctx, "create table orders (id integer primary key)"); err != nil {
		t.Fatal(err)
	}

	var ran atomic.Int32
	var counted atomic.Int64
	started := make(chan struct{})
	err := db.Transaction(ctx, func(ctx context.Context) error {
		if _, err := db.Exec(ctx, "insert into orders (id) values (1)"); err != nil {
			return err
		}
		err := db.Transaction(ctx, func(ctx context.Context) error {
			Background(ctx, func(ctx context.Context) error {
				close(started)
				ran.Add(1)
				count, err := db.Table("orders").Count(ctx)
				counted.Store(int64(count))

				return err
			})

			return nil
		})

		select {
		case <-started:
			t.Error("the work started before the outermost transaction committed")
		case <-time.After(50 * time.Millisecond):
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.WaitBackground(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != 1 || counted.Load() != 1 {
		t.Errorf("the work ran %d times and counted %d orders, want once after the commit, seeing the committed order", ran.Load(), counted.Load())
	}

	rolledBack := errors.New("the card was declined")
	err = db.Transaction(ctx, func(ctx context.Context) error {
		Background(ctx, func(context.Context) error {
			ran.Add(1)
			return nil
		})

		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	if err := app.WaitBackground(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != 1 {
		t.Error("the work of a rolled-back transaction ran")
	}
}

func TestCommandsWaitForTheirBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var done atomic.Bool
		app, _ := backgroundApp(t, nil, func(options *Options) {
			options.Commands = []Command{&testCommand{name: "posts:announce", run: func(ctx context.Context, c *console.Console) error {
				Background(ctx, func(ctx context.Context) error {
					time.Sleep(time.Second)
					done.Store(true)

					return nil
				})

				return nil
			}}}
		})

		if err := app.Call(t.Context(), console.New(nil, io.Discard, io.Discard), "posts:announce"); err != nil {
			t.Fatal(err)
		}
		if !done.Load() {
			t.Error("the command returned before its background work finished")
		}
	})
}

func TestCommandsCutOffBackgroundWorkAtTheShutdownTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := make(chan error, 1)
		app, logs := backgroundApp(t, nil, func(options *Options) {
			options.Commands = []Command{&testCommand{name: "posts:announce", run: func(ctx context.Context, c *console.Console) error {
				Background(ctx, func(ctx context.Context) error {
					<-ctx.Done()
					cause <- context.Cause(ctx)

					return ctx.Err()
				})

				return nil
			}}}
		})

		var stderr bytes.Buffer
		started := time.Now()
		if err := app.Call(t.Context(), console.New(nil, io.Discard, &stderr), "posts:announce"); err != nil {
			t.Fatal(err)
		}

		if waited := time.Since(started); waited != 2*time.Second {
			t.Errorf("the command waited %s for its background work, want the shutdown timeout of 2s", waited)
		}
		if got := <-cause; !errors.Is(got, web.ErrShutdown) {
			t.Errorf("the work's context ended with %v, want web.ErrShutdown", got)
		}
		if !strings.Contains(stderr.String(), "Stopped background work still in progress after 2s.") {
			t.Errorf("the command didn't warn about the work it cut off:\n%s", stderr.String())
		}
		if strings.Contains(logs.String(), "level=ERROR") {
			t.Errorf("work cut off at shutdown was reported:\n%s", logs.String())
		}
	})
}

func TestBackgroundWorkOfACommandAfterOneThatWasCutOffStillRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := make(chan error, 1), make(chan error, 1)
		app, _ := backgroundApp(t, nil, func(options *Options) {
			options.Commands = []Command{&testCommand{name: "posts:announce", run: func(ctx context.Context, c *console.Console) error {
				Background(ctx, func(ctx context.Context) error {
					<-ctx.Done()
					first <- context.Cause(ctx)

					return ctx.Err()
				})

				return nil
			}}, &testCommand{name: "posts:ping", run: func(ctx context.Context, c *console.Console) error {
				Background(ctx, func(ctx context.Context) error {
					// The work takes well under the shutdown timeout.
					select {
					case <-ctx.Done():
						second <- context.Cause(ctx)
					case <-time.After(time.Second):
						second <- nil
					}

					return nil
				})

				return nil
			}}}
		})

		if err := app.Call(t.Context(), console.New(nil, io.Discard, io.Discard), "posts:announce"); err != nil {
			t.Fatal(err)
		}
		if got := <-first; !errors.Is(got, web.ErrShutdown) {
			t.Errorf("the first command's work ended with %v, want web.ErrShutdown", got)
		}

		if err := app.Call(t.Context(), console.New(nil, io.Discard, io.Discard), "posts:ping"); err != nil {
			t.Fatal(err)
		}
		if got := <-second; got != nil {
			t.Errorf("the second command's work started with its context ended by %v", got)
		}
	})
}

// outcome runs as background work and reports the cause of its context
// ending, or nil if it's still live after a minute.
func outcome(ended chan<- error) func(ctx context.Context) {
	return func(ctx context.Context) {
		select {
		case <-ctx.Done():
			ended <- context.Cause(ctx)
		case <-time.After(time.Minute):
			ended <- nil
		}
	}
}

func TestBackgroundWorkStartedWhileItsBeingCutOffIsCutOffToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g group
		during, after := make(chan error, 1), make(chan error, 1)
		g.start(t.Context(), func(ctx context.Context) {
			<-ctx.Done()
			g.start(context.Background(), outcome(during))
		})

		deadline, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if !g.finish(deadline) {
			t.Fatal("finish reported no work still running at the deadline")
		}
		if got := <-during; !errors.Is(got, web.ErrShutdown) {
			t.Errorf("work started while the group was cut off ended with %v, want web.ErrShutdown", got)
		}

		g.start(context.Background(), outcome(after))
		if got := <-after; got != nil {
			t.Errorf("work started after the cut-off started with its context ended by %v", got)
		}
	})
}

func TestOverlappingCutOffsDontKeepNewerWorkFromTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g group
		// The work ignores its context, so it outlasts every finish below.
		g.start(t.Context(), func(context.Context) { time.Sleep(10 * time.Second) })

		finish := func(timeout time.Duration) {
			deadline, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			g.finish(deadline)
		}
		var finishing sync.WaitGroup
		// The first finish cuts off at 1s and is over at 2s, the second
		// cuts off at 1.5s and is over at 2.5s.
		finishing.Go(func() { finish(time.Second) })
		finishing.Go(func() { finish(1500 * time.Millisecond) })

		time.Sleep(2200 * time.Millisecond)
		ended := make(chan error, 1)
		g.start(context.Background(), outcome(ended))
		finishing.Wait()

		finish(time.Millisecond)
		if got := <-ended; !errors.Is(got, web.ErrShutdown) {
			t.Errorf("work started between overlapping cut-offs ended with %v at the next one, want web.ErrShutdown", got)
		}
		g.wait(t.Context())
	})
}

func TestServeWaitsForBackgroundWorkAndRunsShutdownTicks(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var order []string
	var mu sync.Mutex
	record := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, what)
	}

	app, _ := backgroundApp(t, func(route *routing.Router, _ *config.Config) {
		route.Post("/views", func(r *web.Request) *web.Response {
			r.Background(func(ctx context.Context) error {
				close(started)
				<-release
				record("background")

				return nil
			})

			return web.Text("counted")
		})
	}, func(options *Options) {
		options.Ticks = []Tick{{Name: "flush-view-counts", Every: time.Hour, RunOnShutdown: true, Run: func(ctx context.Context) error {
			record("tick")

			return nil
		}}}
	})

	url, stop, done, _ := running(t, app)
	res, err := http.Post(url+"/api/views", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	<-started
	stop()

	select {
	case err := <-done:
		t.Fatalf("serve returned %v while background work was in progress", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("serve returned %v", err)
	}
	if strings.Join(order, ",") != "background,tick" {
		t.Errorf("shutdown ran %v, want the background work, then the shutdown tick", order)
	}
}

func TestTicksRunAtTheirInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var at []string
		start := time.Now()

		app, logs := backgroundApp(t, nil, func(options *Options) {
			options.Ticks = []Tick{
				{Name: "flush-view-counts", Every: 10 * time.Second, Run: func(ctx context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					at = append(at, "flush@"+time.Since(start).String())
					time.Sleep(time.Second)

					return errors.New("the counts table is locked")
				}},
				{Name: "refresh-flags", Every: time.Minute, Immediately: true, Run: func(ctx context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					at = append(at, "refresh@"+time.Since(start).String()+" for "+config.From(ctx).App.Name)

					return nil
				}},
			}
		})

		stop := make(chan struct{})
		ticking := app.startTicks(stop, Host{Kind: HostServer})
		time.Sleep(25 * time.Second)
		close(stop)
		<-ticking

		// flush-view-counts waits 10s after each run, which takes 1s.
		want := "refresh@0s for Laravel flush@10s flush@21s"
		mu.Lock()
		defer mu.Unlock()
		if strings.Join(at, " ") != want {
			t.Errorf("the ticks ran at %v, want %v", at, want)
		}
		if n := strings.Count(logs.String(), "the counts table is locked"); n != 2 || !strings.Contains(logs.String(), "tick=flush-view-counts") {
			t.Errorf("logged %d tick errors, want 2 with the tick's name:\n%s", n, logs.String())
		}
	})
}

func TestTickErrorsAndPanicsAreReported(t *testing.T) {
	var mu sync.Mutex
	var reported []string
	app, _ := backgroundApp(t, nil, func(options *Options) {
		options.Errors.Report = func(ctx context.Context, err error) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, err.Error())
		}
		options.Ticks = []Tick{
			{Name: "flush-view-counts", Every: time.Hour, Run: func(context.Context) error {
				return errors.New("the counts table is locked")
			}},
			{Name: "refresh-flags", Every: time.Hour, Run: func(context.Context) error { panic("the flags broke") }},
		}
	})

	for _, tick := range app.Ticks() {
		<-app.startTick(tick, Host{Kind: HostServer})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 2 || reported[0] != "the counts table is locked" || !strings.Contains(reported[1], "the flags broke") {
		t.Errorf("the report hook got %q, want the tick's error and its panic", reported)
	}
}

func TestTickJitterStaysWithinItsBounds(t *testing.T) {
	tick := Tick{Every: 10 * time.Second, Jitter: 2 * time.Second}
	for range 1000 {
		if wait := tick.wait(); wait < 8*time.Second || wait > 12*time.Second {
			t.Fatalf("waited %s, want 8s to 12s", wait)
		}
	}
}

func TestTicksThatCantRunStopTheApplication(t *testing.T) {
	run := func(context.Context) error { return nil }
	t.Chdir(t.TempDir())
	cfg := config.Default()
	_, err := New(Options{Config: cfg, Ticks: []Tick{
		{Every: time.Second, Run: run},
		{Name: "a", Every: time.Second, Run: run},
		{Name: "a", Every: time.Second, Run: run},
		{Name: "b", Run: run},
		{Name: "c", Every: time.Second, Jitter: time.Second, Run: run},
		{Name: "d", Every: time.Second},
	}})

	for _, want := range []string{
		`the tick "" has no name`,
		`the tick "a" has the name of another tick`,
		`the tick "b" needs an interval longer than zero`,
		`the tick "c" has a jitter of 1s, which must be shorter than its interval of 1s`,
		`the tick "d" has no Run function`,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New returned %v, want an error that says %s", err, want)
		}
	}
}

type tickedCommand struct {
	ticks bool
	ran   func(ctx context.Context)
}

func (c *tickedCommand) Name() string        { return "feeds:watch" }
func (c *tickedCommand) Description() string { return "Watch feeds" }
func (c *tickedCommand) LongRunning() bool   { return true }
func (c *tickedCommand) WithTicks() bool     { return c.ticks }
func (c *tickedCommand) Run(ctx context.Context, _ *console.Console) error {
	if c.ran != nil {
		c.ran(ctx)
	}

	return nil
}

func TestTicksRunInLongRunningCommandsWithTicksAndFilterByHost(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}

	var seenHost Host
	var seenOK bool
	cmd := &tickedCommand{
		ticks: true,
		ran: func(ctx context.Context) {
			seenHost, seenOK = CurrentHost(ctx)
			time.Sleep(35 * time.Millisecond)
		},
	}

	app, _ := backgroundApp(t, nil, func(options *Options) {
		options.Commands = []Command{cmd}
		options.Ticks = []Tick{
			{
				Name:          "server-only",
				Every:         10 * time.Millisecond,
				Immediately:   true,
				RunOnShutdown: true,
				When:          func(h Host) bool { return h.IsServer() },
				Run: func(ctx context.Context) error {
					record("server-only")
					return nil
				},
			},
			{
				Name:          "command-only",
				Every:         time.Hour,
				Immediately:   true,
				RunOnShutdown: true,
				When:          func(h Host) bool { return h.IsCommand() && h.Command == "feeds:watch" },
				Run: func(ctx context.Context) error {
					h, ok := CurrentHost(ctx)
					record(fmt.Sprintf("cmd:%v:%s", ok, h.Command))
					return nil
				},
			},
		}
	})

	if err := app.run(t.Context(), "app", []string{"feeds:watch"}, console.New(nil, io.Discard, io.Discard)); err != nil {
		t.Fatalf("feeds:watch failed: %v", err)
	}
	if !seenOK || !seenHost.IsCommand() || seenHost.Command != "feeds:watch" {
		t.Errorf("CurrentHost in command = (%+v, %v), want HostCommand(feeds:watch)", seenHost, seenOK)
	}

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if slices.Contains(got, "server-only") {
		t.Errorf("server-only tick ran inside command: %v", got)
	}
	// Immediately + RunOnShutdown = 2 runs.
	if len(got) != 2 || got[0] != "cmd:true:feeds:watch" || got[1] != "cmd:true:feeds:watch" {
		t.Errorf("command-only tick events = %v, want 2 runs with HostCommand(feeds:watch)", got)
	}

	// Without WithTicks(), ticks don't run and CurrentHost is false.
	mu.Lock()
	events = nil
	mu.Unlock()
	seenHost, seenOK = Host{}, false
	cmd.ticks = false
	if err := app.run(t.Context(), "app", []string{"feeds:watch"}, console.New(nil, io.Discard, io.Discard)); err != nil {
		t.Fatalf("feeds:watch without ticks failed: %v", err)
	}
	if seenOK {
		t.Errorf("CurrentHost without WithTicks() = %+v, want false", seenHost)
	}
	mu.Lock()
	got = slices.Clone(events)
	mu.Unlock()
	if len(got) != 0 {
		t.Errorf("ticks ran without WithTicks(): %v", got)
	}
}

func TestTicksRunInQueueWorkerWithHostFilter(t *testing.T) {
	var mu sync.Mutex
	var seen []Host

	app, _ := backgroundApp(t, nil, func(options *Options) {
		options.Ticks = []Tick{
			{
				Name:          "server-only",
				Every:         time.Hour,
				RunOnShutdown: true,
				When:          func(h Host) bool { return h.IsServer() },
				Run: func(ctx context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					h, _ := CurrentHost(ctx)
					seen = append(seen, h)
					return nil
				},
			},
			{
				Name:          "worker-high",
				Every:         time.Hour,
				RunOnShutdown: true,
				When:          func(h Host) bool { return h.IsWorker() && slices.Contains(h.Queues, "high") },
				Run: func(ctx context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					h, _ := CurrentHost(ctx)
					seen = append(seen, h)
					return nil
				},
			},
		}
	})

	if err := app.run(t.Context(), "app", []string{"queue:work", "--queue=high,default", "--stop-when-empty"}, console.New(nil, io.Discard, io.Discard)); err != nil {
		t.Fatalf("queue:work failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !seen[0].IsWorker() || !slices.Equal(seen[0].Queues, []string{"high", "default"}) {
		t.Errorf("worker ticks saw %+v, want one HostWorker with queues [high default]", seen)
	}
}
