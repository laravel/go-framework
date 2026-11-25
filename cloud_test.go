package laravel_test

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "github.com/laravel/go-framework"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/console"
	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/db/sqlite"
	"github.com/laravel/go-framework/laraveltest"
	"github.com/laravel/go-framework/queue"
	"github.com/laravel/go-framework/routing"
	"github.com/laravel/go-framework/schedule"
	"github.com/laravel/go-framework/web"
)

// fakeCloud listens where Laravel Cloud's socket would, and returns its
// address and the events it receives, one per line.
func fakeCloud(t *testing.T) (address string, events <-chan map[string]any) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan map[string]any, 64)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				lines := bufio.NewScanner(conn)
				lines.Buffer(nil, 1<<20)
				for lines.Scan() {
					var event map[string]any
					if json.Unmarshal(lines.Bytes(), &event) == nil {
						received <- event
					}
				}
			}()
		}
	}()

	return "tcp://" + listener.Addr().String(), received
}

func nextEvent(t *testing.T, events <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("Laravel Cloud received no event")
		return nil
	}
}

var (
	errImport = errors.New("the import file is missing")
	errPrune  = errors.New("the carts couldn't be pruned")
)

// importJob fails, as a job that a command dispatches might.
type importJob struct {
	Batch int `json:"batch"`
}

func (importJob) Handle(context.Context) error { return errImport }

// importOrders dispatches an importJob.
type importOrders struct{}

func (*importOrders) Name() string        { return "orders:import" }
func (*importOrders) Description() string { return "Queue the import of new orders" }
func (*importOrders) Run(ctx context.Context, _ *console.Console) error {
	_, err := queue.Dispatch(ctx, importJob{Batch: 7})

	return err
}

// mustJSON returns v as JSON, with an object's keys in order.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}

	return string(encoded)
}

func TestErrorsReachLaravelCloudInsteadOfTheLogs(t *testing.T) {
	address, events := fakeCloud(t)
	url := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: url}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cfg := laraveltest.Config()
	cfg.Database.URL = url
	useQueueTables(t, cfg, conn)
	cfg.Cloud = config.LaravelCloud{
		Socket: address,
		Exceptions: &config.CloudExceptions{
			Stop:                       true,
			CaptureRequestPayload:      true,
			RedactRequestPayloadFields: []string{"password"},
			RedactHeaders:              []string{"Authorization"},
		},
		CommandUUID: "comm-0197d1b0-7e5c-7a1f-9c43-2b6f0e8d4a11",
	}
	logs := &lockedBuffer{}
	reported := make(chan error, 8)
	failLine, panicLine, taskLine := 0, 0, 0
	client := laraveltest.New(t, laravel.Options{
		Config:   cfg,
		Drivers:  databaseDrivers,
		Logger:   slog.New(web.LogHandler(slog.NewTextHandler(logs, nil))),
		Errors:   web.Errors{Report: func(_ context.Context, err error) { reported <- err }},
		Jobs:     []any{importJob{}},
		Commands: []laravel.Command{&importOrders{}},
		Schedule: func(_ context.Context, s *schedule.Schedule) {
			_, _, line, _ := runtime.Caller(0)
			taskLine = line + 2
			s.Call("prune-carts", func(context.Context) error { return errPrune })
		},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/orders", func(r *web.Request) *web.Response {
				_, _, line, _ := runtime.Caller(0)
				failLine = line + 2
				return web.Fail(errCardDeclined)
			})
			route.Get("/panic", func(r *web.Request) *web.Response {
				_, _, line, _ := runtime.Caller(0)
				panicLine = line + 2
				panic("the order service is down")
			})
		}},
	})

	t.Run("a request", func(t *testing.T) {
		client.WithHeader("Cloud-Request-ID", "11111111-2222-3333-4444-555555555555").
			WithHeader("Authorization", "Bearer abc123").
			PostJSON("/api/orders", map[string]any{"item": "book", "password": "hunter2"}).
			AssertStatus(500)

		event := nextEvent(t, events)
		execution := event["execution_context"].(map[string]any)
		for name, got := range map[string]any{
			"_cloud_event":   event["_cloud_event"],
			"execution_type": event["execution_type"],
			"trace_id":       event["trace_id"],
			"handled":        event["handled"],
			"message":        event["message"],
			"method":         execution["method"],
			"authorization":  execution["headers"].(map[string]any)["authorization"].([]any)[0],
			"payload":        mustJSON(t, execution["payload"]),
			"route":          execution["route"].(map[string]any)["path"],
			"failed at":      mustJSON(t, event["trace"].([]any)[0]),
			"failed in":      event["trace"].([]any)[1].(map[string]any)["function"],
		} {
			want := map[string]any{
				"_cloud_event":   "exception",
				"execution_type": "request",
				"trace_id":       "11111111-2222-3333-4444-555555555555",
				"handled":        false,
				"message":        "the card was declined",
				"method":         "POST",
				"authorization":  "Bearer [6 bytes redacted]",
				"payload":        `{"item":"book","password":"[7 bytes redacted]"}`,
				"route":          "/api/orders",
				"failed at":      `{"file":"cloud_test.go","line":` + strconv.Itoa(failLine) + `}`,
				// Laravel Cloud labels a line with the next frame's function, as
				// a PHP frame names the function called at its line...
				"failed in": "TestErrorsReachLaravelCloudInsteadOfTheLogs",
			}[name]
			if got != want {
				t.Errorf("%s = %v, want %v", name, got, want)
			}
		}
		if err := <-reported; err != errCardDeclined {
			t.Errorf("the report hook received %v, want the declined card", err)
		}
		if strings.Contains(logs.String(), "the card was declined") {
			t.Errorf("the log has the error that Laravel Cloud received:\n%s", logs)
		}
	})

	t.Run("a panic", func(t *testing.T) {
		client.Get("/api/panic").AssertStatus(500)

		event := nextEvent(t, events)
		first := event["trace"].([]any)[0].(map[string]any)
		if first["file"] != "cloud_test.go" || first["line"] != float64(panicLine) {
			t.Errorf("the panic's trace starts at %v, want the handler's line %d, which panicked", first, panicLine)
		}
		<-reported
	})

	t.Run("a job that a command dispatched", func(t *testing.T) {
		client.Command("orders:import").AssertSuccessful()
		client.Command("queue:work --stop-when-empty").AssertSuccessful()

		event := nextEvent(t, events)
		execution := event["execution_context"].(map[string]any)
		if event["execution_type"] != "job" || event["message"] != errImport.Error() || execution["name"] != "github.com/laravel/go-framework_test.importJob" {
			t.Errorf("Laravel Cloud received %v, want the import job's failure", event)
		}
		if trace := mustJSON(t, event["trace"]); !strings.Contains(trace, `[{"file":"cloud_test.go","line":`) ||
			!strings.Contains(trace, `{"class":"github.com/laravel/go-framework_test.importJob","function":"Handle","type":"."}`) {
			t.Errorf("the job's trace is %s, want its Handle method's line, labeled Handle, since its error holds no line", trace)
		}
		if event["trace_id"] != "0197d1b0-7e5c-7a1f-9c43-2b6f0e8d4a11" {
			t.Errorf("the job's trace_id is %v, want the command's", event["trace_id"])
		}
		if err := <-reported; err != errImport {
			t.Errorf("the report hook received %v, want the job's failure", err)
		}
	})

	t.Run("a scheduled task", func(t *testing.T) {
		client.Command("schedule:run").AssertFailed()

		event := nextEvent(t, events)
		execution := event["execution_context"].(map[string]any)
		if event["execution_type"] != "scheduled_task" || execution["name"] != "prune-carts" || execution["cron"] != "* * * * *" {
			t.Errorf("Laravel Cloud received %v, want the task's failure", event)
		}
		if first := event["trace"].([]any)[0].(map[string]any); first["file"] != "cloud_test.go" || first["line"] != float64(taskLine) {
			t.Errorf("the task's trace starts at %v, want its function on line %d", first, taskLine)
		}
		if err := <-reported; err != errPrune {
			t.Errorf("the report hook received %v, want the task's failure", err)
		}
	})
}
