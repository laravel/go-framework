package laravel

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
)

// generatorApp returns an application whose base path is a new directory.
func generatorApp(t *testing.T) (*App, string) {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	cfg.App.BasePath = dir
	app, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	return app, dir
}

// writeGenerated writes contents to path under dir, creating its directory.
func writeGenerated(t *testing.T, dir, path, contents string) {
	t.Helper()

	path = filepath.Join(dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readGenerated returns the file at path under dir, and fails the test if a
// Go file doesn't parse.
func readGenerated(t *testing.T, dir, path string) string {
	t.Helper()

	source, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(path, ".go") {
		if _, err := parser.ParseFile(token.NewFileSet(), path, source, 0); err != nil {
			t.Errorf("%s doesn't parse: %v", path, err)
		}
	}

	return string(source)
}

func TestMakeView(t *testing.T) {
	app, dir := generatorApp(t)

	if _, stderr, err := runCommand(t, app, "make:view", "about"); err != nil || stderr != "View created at `resources/views/about.html`.\n" {
		t.Fatalf("make:view printed %q with error %v", stderr, err)
	}
	if view := readGenerated(t, dir, "resources/views/about.html"); view != "{{/* The about view. */}}\n<div>\n</div>\n" {
		t.Errorf("resources/views/about.html is %q", view)
	}
	if _, stderr, err := runCommand(t, app, "make:view", "posts.index"); err != nil || stderr != "View created at `resources/views/posts/index.html`.\n" {
		t.Fatalf("make:view with a dotted name printed %q with error %v", stderr, err)
	}
	readGenerated(t, dir, "resources/views/posts/index.html")

	if _, _, err := runCommand(t, app, "make:view", "posts/index"); err == nil || err.Error() != "a view already exists in `resources/views/posts/index.html`" {
		t.Errorf("make:view for an existing view returned %v", err)
	}
	for _, name := range []string{"About", "../about", "posts//index", "posts/", "a b"} {
		if _, _, err := runCommand(t, app, "make:view", "--", name); err == nil {
			t.Errorf("make:view accepted %q", name)
		}
	}
}

func TestMakeRoute(t *testing.T) {
	app, dir := generatorApp(t)

	writeGenerated(t, dir, "go.mod", "module app\n")
	writeGenerated(t, dir, "routes/web.go", `package routes

import (
	"net/http"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/welcome"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Get("/", welcome.Show)

	route.Fallback(func(*web.Request) *web.Response {
		return web.Abort(http.StatusNotFound)
	})
}
`)
	writeGenerated(t, dir, "handlers/welcome/welcome.go", "package welcome\n\nfunc Show() {}\n")
	// The handler's package keeps the name its files declare.
	writeGenerated(t, dir, "handlers/admin/users/users.go", "package adminusers\n\nfunc Index() {}\n\nfunc Destroy() {}\n\nfunc Store() {}\n")

	if _, stderr, err := runCommand(t, app, "make:route", "get", "/admin/users", "admin/users.Index", "--name", "admin.users.index"); err != nil || stderr != "Route `GET /admin/users` added to `routes/web.go`.\n" {
		t.Fatalf("make:route printed %q with error %v", stderr, err)
	}
	if _, _, err := runCommand(t, app, "make:route", "DELETE", "/admin/users/{user}", "admin/users.Destroy"); err != nil {
		t.Fatalf("the second make:route returned %v", err)
	}
	routes := readGenerated(t, dir, "routes/web.go")
	want := `	route.Get("/", welcome.Show)

	route.Get("/admin/users", adminusers.Index).Name("admin.users.index")
	route.Delete("/admin/users/{user}", adminusers.Destroy)
	route.Fallback(`
	if !strings.Contains(routes, want) || strings.Count(routes, `"app/handlers/admin/users"`) != 1 {
		t.Errorf("routes/web.go is:\n%s", routes)
	}

	errorsFor := map[string][]string{
		"`routes/web.go` already has a `GET /admin/users` route":                                                {"GET", "/admin/users", "admin/users.Store"},
		"`handlers/admin/users` has no handler `Search`":                                                        {"GET", "/admin/users/search", "admin/users.Search"},
		"`handlers/posts` has no handler `Index`":                                                               {"GET", "/posts", "posts.Index"},
		"method `FETCH` needs to be GET, POST, PUT, PATCH, DELETE, or OPTIONS":                                  {"FETCH", "/posts", "admin/users.Index"},
		"route path `posts` needs to start with `/` and have no spaces":                                         {"GET", "posts", "admin/users.Index"},
		"handler `users` needs a package and an exported function, such as `posts.Index` or `admin/users.Show`": {"GET", "/posts", "users"},
	}
	for message, args := range errorsFor {
		if _, _, err := runCommand(t, app, append([]string{"make:route", "--"}, args...)...); err == nil || err.Error() != message {
			t.Errorf("make:route %v returned %v, not %q", args, err, message)
		}
	}
	if after := readGenerated(t, dir, "routes/web.go"); after != routes {
		t.Errorf("a failed make:route changed routes/web.go:\n%s", after)
	}

	// A Web function without routes or a fallback gets the route in its body.
	writeGenerated(t, dir, "routes/web.go", "package routes\n\nimport \"go.laravel.com/routing\"\n\nfunc Web(r *routing.Router) {}\n")
	if _, _, err := runCommand(t, app, "make:route", "POST", "/admin/users", "admin/users.Store"); err != nil {
		t.Fatal(err)
	}
	if routes := readGenerated(t, dir, "routes/web.go"); !strings.Contains(routes, "func Web(r *routing.Router) {\n\tr.Post(\"/admin/users\", adminusers.Store)\n}") || !strings.Contains(routes, `"app/handlers/admin/users"`) {
		t.Errorf("routes/web.go is:\n%s", routes)
	}

	if err := os.Remove(filepath.Join(dir, "routes", "web.go")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCommand(t, app, "make:route", "GET", "/admin/users", "admin/users.Index"); err == nil || err.Error() != "`routes/web.go` doesn't exist" {
		t.Errorf("make:route without routes/web.go returned %v", err)
	}
}
