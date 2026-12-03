package wayfinder

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/internal/wayfinder/source"
)

// phpRoutes are the route values PHP Wayfinder's next branch computes for
// part of its workbench: a domain, optional, bound, and defaulted parameters,
// one URI with several actions, one action behind two URIs, the QUERY verb,
// nested names, and names JavaScript doesn't allow.
var phpRoutes = []Route{
	{Controller: "\\App\\Http\\Controllers\\DomainController", Namespace: "App.Http.Controllers.DomainController", Method: "defaultParametersDomain", Path: "/app/workbench/app/Http/Controllers/DomainController.php", URI: "//{defaultDomain}.au/default-parameters-domain/{param}", HasController: true, Line: 12, Verbs: verbs([]string{"get", "head"}), Parameters: []Parameter{{Name: "defaultDomain", Placeholder: "{defaultDomain}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}, {Name: "param", Placeholder: "{param}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\Closure", Method: "__invoke", Name: "home", Path: "/app/workbench/routes/web.php", URI: "/", Invokable: true, Line: 63, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\PostController", Namespace: "App.Http.Controllers.PostController", Method: "show", Name: "posts.show", Path: "/app/workbench/app/Http/Controllers/PostController.php", URI: "/posts/{post}", HasController: true, Line: 24, Verbs: verbs([]string{"get", "head"}), Parameters: []Parameter{{Name: "post", Placeholder: "{post}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\PostController", Namespace: "App.Http.Controllers.PostController", Method: "update", Name: "posts.update", Path: "/app/workbench/app/Http/Controllers/PostController.php", URI: "/posts/{post}", HasController: true, Line: 34, Verbs: verbs([]string{"patch"}), Parameters: []Parameter{{Name: "post", Placeholder: "{post}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\Closure", Method: "__invoke", Name: "invalid#js@name", Path: "/app/workbench/routes/web.php", URI: "/invalid-js-name", Invokable: true, Line: 67, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\OptionalController", Namespace: "App.Http.Controllers.OptionalController", Method: "manyOptional", Path: "/app/workbench/app/Http/Controllers/OptionalController.php", URI: "/many-optional/{one?}/{two?}/{three?}", HasController: true, Line: 12, Verbs: verbs([]string{"post"}), Parameters: []Parameter{{Name: "one", Placeholder: "{one?}", Optional: true, Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}, {Name: "two", Placeholder: "{two?}", Optional: true, Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}, {Name: "three", Placeholder: "{three?}", Optional: true, Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\ModelBindingController", Namespace: "App.Http.Controllers.ModelBindingController", Method: "show", Path: "/app/workbench/app/Http/Controllers/ModelBindingController.php", URI: "/users/{user}", HasController: true, Line: 9, Verbs: verbs([]string{"get", "head"}), Parameters: []Parameter{{Name: "user", Placeholder: "{user}", Key: "id", Types: []string{"number"}, KeyTypes: []string{"number"}}}},
	{Controller: "\\App\\Http\\Controllers\\ModelBindingController", Namespace: "App.Http.Controllers.ModelBindingController", Method: "nullableBinding", Path: "/app/workbench/app/Http/Controllers/ModelBindingController.php", URI: "/users/by-token/{user}", HasController: true, Line: 14, Verbs: verbs([]string{"get", "head"}), Parameters: []Parameter{{Name: "user", Placeholder: "{user}", Key: "remember_token", Types: []string{"string"}, KeyTypes: []string{"string | null"}, NullableKey: true}}},
	{Controller: "\\App\\Http\\Controllers\\UrlDefaultsController", Namespace: "App.Http.Controllers.UrlDefaultsController", Method: "quotedDefaults", Path: "/app/workbench/app/Http/Controllers/UrlDefaultsController.php", URI: "/with-quoted-defaults/{quoted?}", HasController: true, Line: 17, Verbs: verbs([]string{"post"}), Parameters: []Parameter{{Name: "quoted", Placeholder: "{quoted?}", Optional: true, Default: new("say \"hi\" now"), Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\Nested\\NestedController", Namespace: "App.Http.Controllers.Nested.NestedController", Method: "nested", Path: "/app/workbench/app/Http/Controllers/Nested/NestedController.php", URI: "/nested/controller", HasController: true, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\Nested\\NestedController", Namespace: "App.Http.Controllers.Nested.NestedController", Method: "child", Name: "nested.child", Path: "/app/workbench/app/Http/Controllers/Nested/NestedController.php", URI: "/nested/controller/child", HasController: true, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\Nested\\NestedController", Namespace: "App.Http.Controllers.Nested.NestedController", Method: "grandchild", Name: "nested.child.grandchild", Path: "/app/workbench/app/Http/Controllers/Nested/NestedController.php", URI: "/nested/controller/child/grandchild", HasController: true, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\TwoRoutesSameActionController", Namespace: "App.Http.Controllers.TwoRoutesSameActionController", Method: "same", Path: "/app/workbench/app/Http/Controllers/TwoRoutesSameActionController.php", URI: "/two-routes-one-action-1", HasController: true, Line: 7, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\TwoRoutesSameActionController", Namespace: "App.Http.Controllers.TwoRoutesSameActionController", Method: "same", Path: "/app/workbench/app/Http/Controllers/TwoRoutesSameActionController.php", URI: "/two-routes-one-action-2", HasController: true, Line: 7, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\SharedUriController", Namespace: "App.Http.Controllers.SharedUriController", Method: "__invoke", Path: "/app/workbench/app/Http/Controllers/SharedUriController.php", URI: "/shared-uri/{name}", HasController: true, Invokable: true, Line: 7, Verbs: verbs([]string{"get", "head"}), Parameters: []Parameter{{Name: "name", Placeholder: "{name}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\SharedUriController", Namespace: "App.Http.Controllers.SharedUriController", Method: "__invoke", Path: "/app/workbench/app/Http/Controllers/SharedUriController.php", URI: "/shared-uri/{name}", HasController: true, Invokable: true, Line: 7, Verbs: verbs([]string{"post"}), Parameters: []Parameter{{Name: "name", Placeholder: "{name}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\SharedUriController", Namespace: "App.Http.Controllers.SharedUriController", Method: "__invoke", Path: "/app/workbench/app/Http/Controllers/SharedUriController.php", URI: "/shared-uri/{name}", HasController: true, Invokable: true, Line: 7, Verbs: verbs([]string{"put", "patch"}), Parameters: []Parameter{{Name: "name", Placeholder: "{name}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\SearchController", Namespace: "App.Http.Controllers.SearchController", Method: "show", Name: "search.show", Path: "/app/workbench/app/Http/Controllers/SearchController.php", URI: "/search/{type}", HasController: true, Line: 12, Verbs: verbs([]string{"get", "query", "head"}), Parameters: []Parameter{{Name: "type", Placeholder: "{type}", Types: []string{"string", "number"}, KeyTypes: []string{"string", "number"}}}},
	{Controller: "\\App\\Http\\Controllers\\DisallowedMethodNameController", Namespace: "App.Http.Controllers.DisallowedMethodNameController", Method: "delete", Path: "/app/workbench/app/Http/Controllers/DisallowedMethodNameController.php", URI: "/disallowed/delete", HasController: true, Line: 7, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\DisallowedMethodNameController", Namespace: "App.Http.Controllers.DisallowedMethodNameController", Method: "404", Name: "disallowed.404", Path: "/app/workbench/app/Http/Controllers/DisallowedMethodNameController.php", URI: "/disallowed/404", HasController: true, Verbs: verbs([]string{"get", "head"})},
	{Controller: "\\App\\Http\\Controllers\\DisallowedMethodNameController", Namespace: "App.Http.Controllers.DisallowedMethodNameController", Method: "default", Name: "default.login", Path: "/app/workbench/app/Http/Controllers/DisallowedMethodNameController.php", URI: "/disallowed/default", HasController: true, Verbs: verbs([]string{"get", "head"})},
}

// testdata/php holds files PHP Wayfinder generates for these routes, and in
// blocks.txt, blocks of files that also hold workbench routes left out here.
// A block marked (forms) is only generated with form variants.
func TestGenerateMatchesPHPWayfinder(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "php", "blocks.txt"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(strings.TrimPrefix(strings.TrimSuffix(string(data), "\n"), "==> "), "\n\n==> ")

	for _, skipForms := range []bool{false, true} {
		t.Run(fmt.Sprintf("skipForms=%t", skipForms), func(t *testing.T) {
			files := map[string]string{
				"App/Http/Controllers/SharedUriController.ts":    "SharedUriController.ts",
				"App/Http/Controllers/ModelBindingController.ts": "ModelBindingController.ts",
			}
			if skipForms {
				files = map[string]string{"App/Http/Controllers/ModelBindingController.ts": "ModelBindingController.noform.ts"}
			}
			base := t.TempDir()
			check := func() {
				t.Helper()
				if _, err := Generate(phpRoutes, Options{Base: base, SkipForms: skipForms}); err != nil {
					t.Fatal(err)
				}
				got := readTree(t, base)
				for path, fixture := range files {
					want, err := os.ReadFile(filepath.Join("testdata", "php", fixture))
					if err != nil {
						t.Fatal(err)
					}
					if diff := cmp.Diff(string(want), got[path]); diff != "" {
						t.Errorf("%s differs from PHP's (-php +go):\n%s", path, diff)
					}
				}
				for _, block := range blocks {
					path, want, _ := strings.Cut(block, "\n")
					path, formsOnly := strings.CutSuffix(path, " (forms)")
					if formsOnly && skipForms {
						continue
					}
					if _, ok := got[path]; !ok || want == "" {
						t.Fatalf("blocks.txt names %q, which isn't generated or has no block", path)
					}
					if !strings.Contains(got[path], want) {
						t.Errorf("%s is missing PHP's block:\n%s\n\ngot:\n%s", path, want, got[path])
					}
				}
			}
			check()

			// A second run must rewrite a generated file edited to text of the
			// same size.
			name := filepath.Join(base, "routes", "index.ts")
			content, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			edited := header + strings.Repeat("Z", len(content)-len(header))
			if err := os.WriteFile(name, []byte(edited), 0o600); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}

func TestGenerateDeletesFilesFromEarlierRuns(t *testing.T) {
	base := t.TempDir()
	stale := filepath.Join(base, "routes", "old", "index.ts")
	hidden := filepath.Join(base, "routes", ".keep")
	for _, path := range []string{stale, hidden} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(header), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	routes := []Route{{Controller: `\Closure`, Method: "__invoke", Name: "home", URI: "/", Verbs: []Verb{NewVerb("get"), NewVerb("head")}}}
	if _, err := Generate(routes, Options{Base: base}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Dir(stale)); !os.IsNotExist(err) {
		t.Errorf("the stale routes/old directory is still there (%v)", err)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Errorf("the dotfile was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "routes", "index.ts")); err != nil {
		t.Errorf("routes/index.ts wasn't written: %v", err)
	}
}

func TestBarrelMergesADirectoryIntoTheFileOfTheSameName(t *testing.T) {
	files := Render([]Route{
		{Controller: "app/handlers/auth.Login", HasController: true, Namespace: "app.handlers.auth", Method: "login", URI: "/login", Verbs: []Verb{NewVerb("post")}},
		{Controller: "app/handlers/auth.(*Session).Destroy", HasController: true, Namespace: "app.handlers.auth.Session", Method: "destroy", URI: "/logout", Verbs: []Verb{NewVerb("post")}},
	}, Options{SkipRoutes: true})

	barrel := files["app/handlers/index.ts"]
	for _, want := range []string{
		`import auth from "./auth";`,
		`import authNamespace from "./auth/index";`,
		"    auth: Object.assign(auth, authNamespace),\n",
	} {
		if !strings.Contains(barrel, want) {
			t.Errorf("app/handlers/index.ts is missing %q:\n%s", want, barrel)
		}
	}
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := os.DirFS(root)
	files := map[string]string{}
	err := fs.WalkDir(tree, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := fs.ReadFile(tree, path)
		files[path] = string(content)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return files
}

func TestGenerateFollowsSymlinkedOutputAndKeepsLinkedDirectories(t *testing.T) {
	base, shared, kept := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Symlink(shared, filepath.Join(base, "routes")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(kept, filepath.Join(shared, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(kept, filepath.Join(shared, "admin")); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(shared, "user-file.ts")
	if err := os.WriteFile(userFile, []byte("export {}"), 0o600); err != nil {
		t.Fatal(err)
	}

	verbs := []Verb{NewVerb("get"), NewVerb("head")}
	routes := []Route{
		{Controller: `\Closure`, Method: "__invoke", Name: "home", URI: "/", Verbs: verbs},
		{Controller: `\Closure`, Method: "__invoke", Name: "admin.users", URI: "/admin/users", Verbs: verbs},
	}
	if _, err := Generate(routes, Options{Base: base}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(shared, "index.ts")); err != nil {
		t.Errorf("routes/index.ts wasn't written through the symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(kept, "index.ts")); err != nil {
		t.Errorf("routes/admin/index.ts wasn't written through the nested symlink: %v", err)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Errorf("a file behind the symlinked directory was pruned: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(shared, "linked")); err != nil {
		t.Errorf("the symlinked directory was deleted: %v", err)
	}
}

func TestGenerateWritesTheBarrelLastWhenTwoPathsNameOneFile(t *testing.T) {
	// a..b.c's file is routes/a//b/index.ts, which is also routes/a/b's barrel.
	routes := []Route{
		{Controller: `\Closure`, Method: "__invoke", Name: "a..b.c", URI: "/c", Verbs: []Verb{NewVerb("get")}},
	}
	want := Render(routes, Options{})["routes/a/b/index.ts"]
	for range 20 {
		base := t.TempDir()
		if _, err := Generate(routes, Options{Base: base}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(base, "routes", "a", "b", "index.ts"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("routes/a/b/index.ts = %q, want the barrel %q", got, want)
		}
	}
}

func TestGenerateChecksAndPrunesOnlyItsOwnFiles(t *testing.T) {
	base := t.TempDir()
	verbs := []Verb{NewVerb("get")}
	routes := []Route{
		{Controller: `\Closure`, Method: "__invoke", Name: "home", URI: "/", Verbs: verbs},
		{Controller: `\Closure`, Method: "__invoke", Name: "posts.index", URI: "/posts", Verbs: verbs},
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(base, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Generate(routes, Options{Base: base}); err != nil {
		t.Fatal(err)
	}
	write("routes/stale/index.ts", header+"export {}")
	write("mine.ts", "export {}")
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(base, "index.ts"), old, old); err != nil {
		t.Fatal(err)
	}

	changes, err := Generate(routes[:1], Options{Base: base, Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Written) > 0 ||
		!slices.Equal(changes.Removed, []string{"routes/posts/index.ts", "routes/stale/index.ts"}) {
		t.Errorf("--check reports %+v", changes)
	}
	if _, err := os.Stat(filepath.Join(base, "routes/stale/index.ts")); err != nil {
		t.Errorf("--check removed a file: %v", err)
	}

	if _, err := Generate(routes[:1], Options{Base: base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "routes/stale")); !os.IsNotExist(err) {
		t.Errorf("a stale generated file or its directory was kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "mine.ts")); err != nil {
		t.Errorf("a file without the header was removed: %v", err)
	}

	changes, err = Generate(routes[:1], Options{Base: base, Check: true})
	if err != nil || len(changes.Written)+len(changes.Removed) > 0 {
		t.Errorf("an up-to-date directory reports %+v, %v", changes, err)
	}
	if after, err := os.Stat(filepath.Join(base, "index.ts")); err != nil || !after.ModTime().Equal(old) {
		t.Errorf("the unchanged helper was rewritten: %v", err)
	}

	write("routes/index.ts", "export const home = 1")
	var foreign *ForeignFileError
	if _, err := Generate(routes[:1], Options{Base: base}); !errors.As(err, &foreign) {
		t.Errorf("a file Wayfinder didn't write was replaced: %v", err)
	}
}

func TestGenerateKeepsWhatItDidntWrite(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{"storage/logs", "empty"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "storage/logs/.gitignore"), []byte("*"), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := []Route{{Controller: `\Closure`, Method: "__invoke", Name: "home", URI: "/", Verbs: []Verb{NewVerb("get")}}}
	if _, err := Generate(routes, Options{Base: base}); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"storage/logs/.gitignore", "empty"} {
		if _, err := os.Stat(filepath.Join(base, kept)); err != nil {
			t.Errorf("%s was removed: %v", kept, err)
		}
	}

	if err := os.WriteFile(filepath.Join(base, "index.ts"), []byte("export const mine = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var foreign *ForeignFileError
	if _, err := Generate(routes, Options{Base: base}); !errors.As(err, &foreign) {
		t.Errorf("a root index.ts that isn't the helper was replaced: %v", err)
	}
}

func TestGenerateRenamesARouteOnlyByCase(t *testing.T) {
	// A symlink makes routes/posts the same directory as routes/Posts, as a
	// case-insensitive disk does.
	base := t.TempDir()
	route := func(name string) []Route {
		return []Route{{Controller: `\Closure`, Method: "__invoke", Name: name, URI: "/posts", Verbs: []Verb{NewVerb("get")}}}
	}
	if _, err := Generate(route("Posts.index"), Options{Base: base}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Posts", filepath.Join(base, "routes", "posts")); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(route("posts.index"), Options{Base: base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "routes", "posts", "index.ts")); err != nil {
		t.Errorf("the renamed route's file was removed after it was written: %v", err)
	}
}

func TestGenerateRunsAtTheSameTime(t *testing.T) {
	// Five copies of phpRoutes under other names give the runs more files to
	// race on.
	var routes []Route
	for i := range 5 {
		for _, route := range phpRoutes {
			if route.Name != "" {
				route.Name = fmt.Sprintf("copy%d.%s", i, route.Name)
			}
			if route.Namespace != "" {
				route.Namespace = fmt.Sprintf("Copy%d.%s", i, route.Namespace)
			}
			routes = append(routes, route)
		}
	}
	base := t.TempDir()
	for range 20 {
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := Generate(routes, Options{Base: base})
				errs <- err
			}()
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
	}
}

// BenchmarkGenerate generates phpRoutes, with forms, into a fresh directory
// each time.
func BenchmarkGenerate(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Generate(phpRoutes, Options{Base: b.TempDir()}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRenderNamesTheInertiaComponents(t *testing.T) {
	routes := []Route{
		{See: "app/handlers.Dashboard", Controller: "app/handlers.Dashboard", HasController: true, Namespace: "app.handlers", Method: "dashboard", URI: "/dashboard", Verbs: []Verb{NewVerb("get"), NewVerb("head")}},
		{See: "app/handlers.Conditional", Controller: "app/handlers.Conditional", HasController: true, Namespace: "app.handlers", Method: "conditional", URI: "/conditional", Verbs: []Verb{NewVerb("get"), NewVerb("head")}},
	}
	pages := []source.Page{
		{Component: "Dashboard", See: "app/handlers.Dashboard"},
		{Component: "Conditional/Authenticated", See: "app/handlers.Conditional"},
		{Component: "Conditional/Guest", See: "app/handlers.Conditional"},
		{Component: "Conditional/Guest", See: "app/handlers.Conditional"},
	}
	// The lines PHP Wayfinder next writes with WAYFINDER_GENERATE_INERTIA_COMPONENT.
	want := []string{
		"    component: \"Dashboard\",\n} satisfies RouteDefinition<[\"get\",\"head\"], string>",
		`dashboard.withComponent = (options?: RouteQueryOptions) => ({ ...dashboard(options), component: "Dashboard" })`,
		`dashboardForm.withComponent = (options?: RouteQueryOptions) => ({ ...dashboardForm(options), component: "Dashboard" })`,
		"    component: { \"Conditional/Authenticated\": \"Conditional/Authenticated\", \"Conditional/Guest\": \"Conditional/Guest\" },\n} satisfies RouteDefinition<[\"get\",\"head\"], Record<string, string>>",
		`conditional.withComponent = (component: "Conditional/Authenticated" | "Conditional/Guest", options?: RouteQueryOptions) => ({ ...conditional(options), component })`,
		`conditionalForm.withComponent = (component: "Conditional/Authenticated" | "Conditional/Guest", options?: RouteQueryOptions) => ({ ...conditionalForm(options), component })`,
	}

	file := Render(routes, Options{InertiaComponent: true, Types: source.Types{Pages: pages}})["app/handlers.ts"]
	for _, line := range want {
		if !strings.Contains(file, line) {
			t.Errorf("app/handlers.ts is missing %q:\n%s", line, file)
		}
	}
	if file := Render(routes, Options{Types: source.Types{Pages: pages}})["app/handlers.ts"]; strings.Contains(file, "component") {
		t.Errorf("app/handlers.ts names a component without InertiaComponent:\n%s", file)
	}
}
