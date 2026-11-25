package laravel

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/terminal"
	"github.com/laravel/go-framework/log"
	"github.com/laravel/go-framework/routing"
	"github.com/laravel/go-framework/web"
)

func TestLocalRequestLogLinesAreShort(t *testing.T) {
	var logged bytes.Buffer
	logger := slog.New(requestLines{slog.NewTextHandler(&logged, nil), &logged, terminal.Plain})
	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.App.Env = config.Local
	app, err := New(Options{
		Config: cfg,
		Logger: logger,
		Routes: Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/users/{user}", show)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/api/users/7", nil))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/api/users/Taylor%20Otwell", nil))
	logger.Warn("the cache is cold", "store", "memory")

	lines := strings.Split(logged.String(), "\n")
	if !regexp.MustCompile(`^GET     /api/users/7  200  \d+\.\dms$`).MatchString(lines[0]) {
		t.Errorf("the request was logged as %q", lines[0])
	}
	if !regexp.MustCompile(`^GET     /api/users/Taylor Otwell  200  \d+\.\dms$`).MatchString(lines[1]) {
		t.Errorf("the request for a path with a space was logged as %q", lines[1])
	}
	if !strings.Contains(lines[2], `level=WARN msg="the cache is cold" store=memory`) {
		t.Errorf("the warning was logged as %q", lines[2])
	}
}

func TestDailyChannelWritesTodaysFileAtItsOwnLevelAndKeepsTheNewestDays(t *testing.T) {
	t.Chdir(t.TempDir())
	base := t.TempDir()
	logs := filepath.Join(base, "storage", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"laravel-2026-01-01.log", "laravel-2026-01-02.log", "laravel-2026-01-03.log", "laravel-notes.log"} {
		if err := os.WriteFile(filepath.Join(logs, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Default()
	cfg.App.BasePath = base
	cfg.Log.Channels = []config.LogChannel{{Name: "daily", Level: slog.LevelWarn, Format: "json"}}
	cfg.Log.Days = 2
	app, err := New(Options{
		Config: cfg,
		Routes: Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/users/{user}", show)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/api/users/7", nil))
	app.kernel.Logger.Warn("the cache is cold", "store", "memory")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	today := "laravel-" + time.Now().Format(time.DateOnly) + ".log"
	entries, err := os.ReadDir(logs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"laravel-2026-01-03.log", today, "laravel-notes.log"}; !slices.Equal(names, want) {
		t.Errorf("storage/logs holds %q, want %q", names, want)
	}

	written, err := os.ReadFile(filepath.Join(logs, today))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(written)), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN","msg":"the cache is cold","store":"memory"`) {
		t.Errorf("today's file holds %q, want only the warning, as JSON", written)
	}
}

func TestInvalidLogChannelsAreAllReported(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.App.BasePath = t.TempDir()
	cfg.Log.Channels = []config.LogChannel{{Name: "slack"}, {Name: "stdout", Format: "xml"}, {Name: "stderr"}, {Name: "stderr"}}

	_, err := New(Options{Config: cfg})
	if err == nil {
		t.Fatal("New succeeded, want the invalid channels reported")
	}
	for _, want := range []string{
		`log: "slack" isn't a log channel: stderr, stdout, daily, or laravel-cloud-socket`,
		`log: the stdout channel's format is "xml", which isn't text or json`,
		`log: the stderr channel is listed twice`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("New() = %v\nwant it to contain %q", err, want)
		}
	}
}

func TestPackageLogLevelsFilterByCallerPackage(t *testing.T) {
	var buf bytes.Buffer
	base := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	handler := packageLevels{
		Handler: base,
		base:    slog.LevelWarn,
		overrides: map[string]slog.Level{
			"go-framework": slog.LevelDebug,
		},
	}
	logger := slog.New(handler)
	logger.Debug("visible from go-framework")

	if !strings.Contains(buf.String(), "visible from go-framework") {
		t.Errorf("log output = %q, want debug line from matched package", buf.String())
	}

	buf.Reset()
	strict := slog.New(packageLevels{
		Handler:   base,
		base:      slog.LevelWarn,
		overrides: map[string]slog.Level{"sms": slog.LevelDebug},
	})
	strict.Info("suppressed info")
	strict.Warn("visible warn")
	if strings.Contains(buf.String(), "suppressed info") || !strings.Contains(buf.String(), "visible warn") {
		t.Errorf("log output = %q, want warn only", buf.String())
	}
}

func TestLaravelCloudSocketChannelWritesMonologLinesWithTheContextsValuesApart(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan map[string]any, 8)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			var line map[string]any
			if json.Unmarshal(lines.Bytes(), &line) == nil {
				received <- line
			}
		}
	}()

	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.Log.Format = "json"
	cfg.Log.Channels = []config.LogChannel{{Name: "laravel-cloud-socket"}}
	cfg.Cloud.Socket = "tcp://" + listener.Addr().String()
	var app *App
	app, err = New(Options{
		Config: cfg,
		Routes: Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders/{order}", func(r *web.Request) *web.Response {
				app.kernel.Logger.With("shipment", "ups").InfoContext(log.With(r, "tenant", "acme"), "order shipped", slog.Group("order", "id", 42))

				return web.NoContent()
			})
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "http://localhost/api/orders/42", nil)
	request.Header.Set("Cloud-Request-ID", "11111111-2222-3333-4444-555555555555")
	app.ServeHTTP(httptest.NewRecorder(), request)

	var line map[string]any
	select {
	case line = <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("Laravel Cloud's socket received no line")
	}
	extra, _ := line["extra"].(map[string]any)
	if id, _ := extra["request_id"].(string); id == "" {
		t.Errorf("the line's extra is %v, want the request's ID", extra)
	}
	delete(extra, "request_id")
	delete(line, "datetime")
	got, _ := json.Marshal(line, json.Deterministic(true))
	want := `{"channel":"production","cloud_request_id":"11111111-2222-3333-4444-555555555555",` +
		`"context":{"order":{"id":42},"shipment":"ups"},"extra":{"tenant":"acme"},"level":200,"level_name":"INFO","message":"order shipped"}`
	if string(got) != want {
		t.Errorf("the socket received\n%s\nwant\n%s", got, want)
	}
}
