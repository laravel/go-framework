package laravel_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/crypt"
	"go.laravel.com/internal/wayfinder/testapp"
)

func generate(t *testing.T, appURL string, args ...string) string {
	t.Helper()

	return generateWith(t, func(cfg *config.Config) { cfg.App.URL = appURL }, args...)
}

// generateWith runs wayfinder:generate with args, after configure changes
// the application's configuration.
func generateWith(t *testing.T, configure func(*config.Config), args ...string) string {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.App.Env = config.Testing
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	cfg.App.BasePath = root
	configure(cfg)

	app, err := laravel.New(laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{Web: testapp.Web},
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	var out, errs bytes.Buffer
	args = append([]string{"wayfinder:generate", "--path=" + dir}, args...)
	if err := app.Call(t.Context(), console.New(nil, &out, &errs), args...); err != nil {
		t.Fatalf("wayfinder:generate: %v\n%s", err, errs.String())
	}
	if !strings.Contains(errs.String(), "TypeScript files in `"+dir+"`") {
		t.Errorf("output = %q", errs.String())
	}

	return dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

const handlers = "go_laravel_com/internal/wayfinder/testapp/handlers/"

func TestGenerate(t *testing.T) {
	dir := generate(t, "http://localhost")

	posts := read(t, filepath.Join(dir, handlers+"posts.ts"))
	for _, want := range []string{
		" * @see go.laravel.com/internal/wayfinder/testapp/handlers/posts.Show\n * @see internal/wayfinder/testapp/handlers/posts/posts.go:15\n",
		"export const show = (args: { post: number | { id: number } }",
		"export const byPermalink = (args: { post: string | { permalink: string } }",
		"export const team = (args: { team: string | { slug: string } }",
		"export const deleteMethod = (args: { post: string | number }",
		"const posts = {\n    index,\n    show,\n    delete: deleteMethod,\n    byPermalink,\n    team,\n    archive,\n    comment,\n    tag,\n}",
		"export const comment = (args: { comment: number | { id: number } }",
		"(args: { tag: number | { score: number } }",
		"export const archive = {\n    \"/archive\": archive",
		"export const index = {\n    \"//{team}.example.com/home\": index",
	} {
		if !strings.Contains(posts, want) {
			t.Errorf("posts.ts is missing %q", want)
		}
	}
	for file, want := range map[string]string{
		"posts/Admin.ts":    "export const htmlReport = ",
		"posts/Pages.ts":    "export const index = ",
		"posts/Resource.ts": "export const show = ",
	} {
		if got := read(t, filepath.Join(dir, handlers+file)); !strings.Contains(got, want) {
			t.Errorf("%s is missing %q:\n%s", file, want, got)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 4 {
		t.Errorf("%s holds %v, want only go_laravel_com, routes, index.ts, and types.d.ts: standard handlers have no actions", dir, entries)
	}
	types := read(t, filepath.Join(dir, "types.d.ts"))
	for _, want := range []string{
		"export namespace models {\n",
		"export type Post = { ID: number, Title: string, Slug: string }",
		"Posts?: go_laravel_com.internal.wayfinder.testapp.models.Post[]",
		"export namespace Admin {\n",
		"export type Request = Record<string, unknown>",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("types.d.ts is missing %q:\n%s", want, types)
		}
	}

	routes := read(t, filepath.Join(dir, "routes/index.ts"))
	if !strings.Contains(routes, " * @see internal/wayfinder/testapp/routes.go:28\n * @route \"/about\"\n */\nexport const about = ") {
		t.Errorf("routes/index.ts has no about route pointing at its closure:\n%s", routes)
	}
	if !strings.Contains(routes, "export const hook = ") {
		t.Error("routes/index.ts has no hook route")
	}
	if strings.Contains(routes, "fallback") {
		t.Error("routes/index.ts names the fallback route")
	}
	if show := read(t, filepath.Join(dir, "routes/posts/index.ts")); !strings.Contains(show, "export const destroy = ") {
		t.Error("routes/posts/index.ts has no destroy route")
	}
}

func TestGeneratePrefixesTheAppURLPath(t *testing.T) {
	dir := generate(t, "https://example.com/app/")

	if posts := read(t, filepath.Join(dir, "routes/posts/index.ts")); !strings.Contains(posts, "url: \"/app/posts/{post}\",") {
		t.Errorf("routes/posts/index.ts does not prefix /app:\n%s", posts)
	}
}

func TestGenerateFollowsTheWayfinderConfig(t *testing.T) {
	dir := generateWith(t, func(cfg *config.Config) {
		// Patterns match the URI without APP_URL's path, as Laravel's uri().
		cfg.App.URL = "https://example.com/app"
		cfg.Wayfinder.Actions = false
		cfg.Wayfinder.FormVariant = false
		cfg.Wayfinder.IgnoreNames = []string{"admin.*"}
		cfg.Wayfinder.IgnoreURLs = []string{"teams/*"}
	}, "--fresh", "--with-form", "--skip-database")

	if _, err := os.Stat(filepath.Join(dir, "go_laravel_com/internal/wayfinder/testapp/handlers")); !os.IsNotExist(err) {
		t.Errorf("Actions off wrote the handlers' files: %v", err)
	}
	if posts := read(t, filepath.Join(dir, "routes/posts/index.ts")); strings.Contains(posts, ".form = ") {
		t.Error("FormVariant off wrote form variants")
	}
	for _, ignored := range []string{"routes/admin/index.ts", "routes/teams/index.ts"} {
		if _, err := os.Stat(filepath.Join(dir, ignored)); !os.IsNotExist(err) {
			t.Errorf("an ignored route wrote %s: %v", ignored, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "routes/team/index.ts")); err != nil {
		t.Errorf("teams/* left out the domain route team.home: %v", err)
	}
}

func TestGenerateCheck(t *testing.T) {
	dir := generate(t, "http://localhost")
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	app := wayfinderApp(t, config.Testing, root)
	check := func() (string, error) {
		var errs bytes.Buffer
		err := app.Call(t.Context(), console.New(nil, &bytes.Buffer{}, &errs), "wayfinder:generate", "--path="+dir, "--check")

		return errs.String(), err
	}

	if out, err := check(); err != nil || !strings.Contains(out, "is up to date") {
		t.Fatalf("--check on fresh files = %v, %q", err, out)
	}
	header := []byte("// This file is auto-generated by Laravel Wayfinder.\n// Do not edit this file directly, any changes will be overwritten.\n\n")
	stale := filepath.Join(dir, "routes/posts/index.ts")
	if err := os.WriteFile(stale, header, 0o600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "routes/gone/index.ts")
	if err := os.MkdirAll(filepath.Dir(gone), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gone, header, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := check()
	exit, ok := errors.AsType[*console.ExitError](err)
	if !ok || exit.Code != 1 || !strings.Contains(out, "`routes/posts/index.ts` is out of date") || !strings.Contains(out, "`routes/gone/index.ts` is no longer generated") {
		t.Errorf("--check on stale files = %v, %q, want exit 1 naming both", err, out)
	}
	if got := read(t, stale); strings.Contains(got, "export") {
		t.Error("--check rewrote the stale file")
	}
	if _, err := os.Stat(gone); err != nil {
		t.Errorf("--check removed the file no longer generated: %v", err)
	}
}

func TestServeRefreshesWayfinderLocally(t *testing.T) {
	for _, env := range []config.Environment{config.Local, config.Production} {
		t.Run(string(env), func(t *testing.T) {
			base := t.TempDir()
			if err := os.MkdirAll(filepath.Join(base, "resources", "js"), 0o750); err != nil {
				t.Fatal(err)
			}
			app := wayfinderApp(t, env, base)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var errs bytes.Buffer
			if err := app.Call(ctx, console.New(nil, &bytes.Buffer{}, &errs), "serve", "--port=0"); err != nil {
				t.Fatal(err)
			}
			local := env == config.Local
			if reported := strings.Contains(errs.String(), "TypeScript files in"); reported != local {
				t.Errorf("serve reported an update = %v, want %v: %q", reported, local, errs.String())
			}
			_, err := os.Stat(filepath.Join(base, "resources/js/wayfinder/routes/posts/index.ts"))
			if generated := err == nil; generated != local {
				t.Errorf("serve generated the TypeScript = %v, want %v", generated, local)
			}
		})
	}
}

func wayfinderApp(t *testing.T, env config.Environment, basePath string) *laravel.App {
	t.Helper()
	cfg := config.Default()
	cfg.App.Env = env
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	cfg.App.BasePath = basePath
	cfg.App.URL = "http://localhost"
	app, err := laravel.New(laravel.Options{Config: cfg, Routes: laravel.Routes{Web: testapp.Web}})
	if err != nil {
		t.Fatal(err)
	}

	return app
}

func TestGenerateTakesTheVitePluginsSkipFlags(t *testing.T) {
	dir := generate(t, "http://localhost", "--skip-routes")

	if _, err := os.Stat(filepath.Join(dir, "routes")); !os.IsNotExist(err) {
		t.Errorf("--skip-routes wrote the routes directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, handlers+"posts.ts")); err != nil {
		t.Errorf("--skip-routes left out the handlers' files: %v", err)
	}
}

func TestGenerateFailsOnABasePathThatIsntAModule(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	app := wayfinderApp(t, config.Testing, root)
	err = app.Call(t.Context(), console.New(nil, &bytes.Buffer{}, &bytes.Buffer{}), "wayfinder:generate", "--path="+t.TempDir(), "--base-path=docs")
	if err == nil || !strings.Contains(err.Error(), "isn't a Go module") {
		t.Errorf("--base-path=docs = %v, want it to fail", err)
	}
}
