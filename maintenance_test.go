package laravel

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"go.laravel.com/config"
	"go.laravel.com/internal/maintenance"
	"go.laravel.com/webtest"
)

func TestDownAnswersEveryRequestWithA503UntilUp(t *testing.T) {
	dir := t.TempDir()
	app := application(t, dir, func(cfg *config.Config) { cfg.App.BasePath = dir })
	client := webtest.New(t, app).WithoutRedirects()

	client.Get("/users/1").AssertOK()
	if IsDownForMaintenance(app.Context(t.Context())) {
		t.Fatal("IsDownForMaintenance = true before down")
	}

	stdout, _, err := runCommand(t, app, "down", "--retry=60", "--refresh=15", "--secret=let-me-in")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "http://localhost/let-me-in") {
		t.Errorf("down didn't print the bypass URL:\n%s", stdout)
	}
	if !IsDownForMaintenance(app.Context(t.Context())) {
		t.Fatal("IsDownForMaintenance = false after down")
	}

	client.Get("/users/1").
		AssertStatus(http.StatusServiceUnavailable).
		AssertHeader("Retry-After", "60").
		AssertHeader("Refresh", "15")
	client.Get("/up").AssertOK()

	visitor := webtest.New(t, app).WithoutRedirects()
	visitor.Get("/let-me-in").AssertRedirect("/").AssertCookiePresent(maintenance.CookieName)
	visitor.Get("/users/1").AssertOK()
	visitor.WithCookie(maintenance.CookieName, "forged").Get("/users/1").AssertStatus(http.StatusServiceUnavailable)

	stdout, _, _ = runCommand(t, app, "down")
	if !strings.Contains(stdout, "already down") {
		t.Errorf("a second down said:\n%s", stdout)
	}

	if _, _, err := runCommand(t, app, "up"); err != nil {
		t.Fatal(err)
	}
	client.Get("/users/1").AssertOK()
	stdout, _, _ = runCommand(t, app, "up")
	if !strings.Contains(stdout, "already up") {
		t.Errorf("a second up said:\n%s", stdout)
	}
}

func TestDownRedirectsAndRendersAView(t *testing.T) {
	dir := t.TempDir()
	app, err := New(Options{
		Config: func() *config.Config {
			cfg := config.Default()
			cfg.App.Env = config.Testing
			cfg.App.BasePath = dir
			return cfg
		}(),
		Views: fstest.MapFS{"maintenance.html": {Data: []byte(`<h1>Back in {{.RetryAfter}} seconds</h1>`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := webtest.New(t, app).WithoutRedirects()

	if _, _, err := runCommand(t, app, "down", "--render=maintenance", "--retry=30", "--status=500"); err != nil {
		t.Fatal(err)
	}
	client.Get("/anything").AssertStatus(http.StatusInternalServerError).AssertSee("Back in 30 seconds")

	if _, _, err := runCommand(t, app, "up"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCommand(t, app, "down", "--redirect=/status"); err != nil {
		t.Fatal(err)
	}
	client.Get("/anything").AssertRedirect("/status")
	client.Get("/status").AssertStatus(http.StatusServiceUnavailable)

	if _, _, err := runCommand(t, app, "up"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCommand(t, app, "down", "--render=missing"); err == nil || !strings.Contains(err.Error(), `no view named "missing"`) {
		t.Errorf("down --render=missing = %v", err)
	}
}

func TestADownFileFromLaravelClassicPutsTheApplicationDown(t *testing.T) {
	dir := t.TempDir()
	app := application(t, dir, func(cfg *config.Config) { cfg.App.BasePath = dir })
	path := filepath.Join(dir, "storage", "framework", "down")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	classic := `{"except":["users/*"],"redirect":null,"retry":null,"refresh":null,"secret":null,"status":503,"template":null}`
	if err := os.WriteFile(path, []byte(classic), 0o644); err != nil {
		t.Fatal(err)
	}

	client := webtest.New(t, app)
	client.Get("/users/1").AssertOK()
	client.Get("/api/orders").AssertStatus(http.StatusServiceUnavailable)
}
