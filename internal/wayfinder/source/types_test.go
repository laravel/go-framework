package source_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.laravel.com/internal/wayfinder/source"
)

// plain writes a type's references as Import.Path.Name.
func plain(ts string) string {
	return source.Refs(ts, func(importPath, name string) string { return importPath + "." + name })
}

func TestTypes(t *testing.T) {
	types, err := source.Open("testdata/types").Types(source.TypeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	decls := map[string]source.Decl{}
	for _, d := range types.Decls {
		decls[d.ImportPath+"."+d.Name] = d
	}
	for name, want := range map[string]string{
		// encoding/json/v2: json names, else the Go name; - and unexported
		// fields hidden; omitzero makes a key optional and drops null.
		"example.com/app/models.Post": "{ id: number, title: string, body: string | null, status: example.com/app/models.Status, " +
			"published_at?: string, author?: example.com/app/models.Author, Tags: string[] }",
		"example.com/app/models.Author":       "{ id: number, posts?: example.com/app/models.Post[] }",
		"example.com/app/models.Status":       `"draft" | "published"`,
		"example.com/app/models.Priority":     "1 | 2",
		"example.com/app/handlers.Dashboard":  "{ total: number }",
		"example.com/app/events.OrderShipped": "{ order_id: number }",
	} {
		if got := plain(decls[name].Type); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if _, ok := decls["example.com/app/models.Debug"]; ok {
		t.Error("Debug is marked //wayfinder:ignore but was declared")
	}
	if _, ok := decls["example.com/app/models.User"]; ok {
		t.Error("User is renamed Author but was declared as User")
	}
	if got := decls["example.com/app/models.Status"]; got.Doc[0] != "Status is a post's state." || got.Path != "models/models.go" {
		t.Errorf("Status's doc and path = %q, %s", got.Doc, got.Path)
	}

	pages := map[string]source.Page{}
	for _, p := range types.Pages {
		pages[p.Component] = p
	}
	if got, want := plain(pages["posts/show"].Props), "{ post: example.com/app/models.Post, auth: { user: string }, count: number, "+
		"debug: unknown, related?: example.com/app/models.Post[] }"; got != want {
		t.Errorf("posts/show's props = %s, want %s", got, want)
	}
	if got := plain(pages["Dashboard"].Props); got != "example.com/app/handlers.Dashboard" {
		t.Errorf("Dashboard's props = %s", got)
	}

	if got, want := plain(types.Shared), "{ appName: string, user: example.com/app/models.Author | null }"; got != want || !types.AllErrors {
		t.Errorf("shared = %s, %t, want %s, true", got, types.AllErrors, want)
	}
	if !slices.Equal(types.Channels, []string{"orders.{order}", "user.{id}.notifications"}) {
		t.Errorf("channels = %v", types.Channels)
	}
	if len(types.Events) != 2 || types.Events[1].Name != "ping" || types.Events[1].Payload != "{ at: string }" {
		t.Errorf("events = %+v", types.Events)
	}
	// Input is written inline, with fields optional unless their rules
	// require them.
	if got, want := plain(types.Requests["example.com/app/handlers.Store"]), "{ title: string, body?: string | null, status?: string }"; got != want {
		t.Errorf("Store's request = %s, want %s", got, want)
	}
	if _, ok := decls["example.com/app/handlers.StorePost"]; ok {
		t.Error("StorePost is only input but was declared")
	}

	for name, want := range map[string]string{
		// Converted constants count, and repeated values appear once.
		"example.com/app/shapes.Kind": `"a" | "b"`,
		// A generic embedded struct is inlined; clashing names are dropped;
		// the output shape of Address isn't the input one.
		"example.com/app/shapes.Place":   "{ id: number, address: example.com/app/shapes.Address }",
		"example.com/app/shapes.Address": "{ street: string, city: string }",
		// Recursion stops at the repeat.
		"example.com/app/shapes.Forest": "{ tree: { value: string, children: (unknown | null)[] }, loop: example.com/app/shapes.Loop }",
		"example.com/app/shapes.Loop":   "{ b?: number, a: number }",
	} {
		if got := plain(decls[name].Type); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if got, want := plain(types.Requests["example.com/app/shapes.Save"]), "{ street?: string, city?: string }"; got != want {
		t.Errorf("Save's request = %s, want %s", got, want)
	}
}

func TestTypesRejectsTwoTypesOfOneName(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/clash\n")
	write("a.go", "package clash\n\n//wayfinder:type\ntype A struct{}\n\n//wayfinder:type\n//wayfinder:rename A\ntype B struct{}\n")
	if _, err := source.Open(dir).Types(source.TypeOptions{}); err == nil {
		t.Error("two types named A in one package were accepted")
	}
}

func TestTypesChecksWhatTheSourceCantShow(t *testing.T) {
	for name, tt := range map[string]struct {
		source string
		shared string
		fails  bool
	}{
		"a Record hiding TypeScript's": {
			source: "package app\n\nimport \"go.laravel.com/web\"\n\n//wayfinder:type\ntype Record struct{}\n\nfunc Show(*web.Request) *web.Response { return nil }\n",
			fails:  true,
		},
		"a File no type of its namespace uses": {
			source: "package app\n\n//wayfinder:type\ntype File struct{ Name string }\n",
		},
		"a middleware that shares nothing": {
			source: "package app\n\nimport \"go.laravel.com/inertia\"\n\nvar m = inertia.Middleware{ErrorPage: \"Error\"}\n",
		},
		"a middleware whose Share the source doesn't show": {
			source: "package app\n\nimport \"go.laravel.com/inertia\"\n\ntype s struct{}\n\nfunc (s) share() {}\n\nvar m = inertia.Middleware{Share: s{}.share}\n",
			shared: "Record<string, unknown>",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, content := range map[string]string{"go.mod": "module example.com/app\n", "app.go": tt.source} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			types, err := source.Open(dir).Types(source.TypeOptions{})
			if (err != nil) != tt.fails {
				t.Fatalf("Types() error = %v, want failure %t", err, tt.fails)
			}
			if types.Shared != tt.shared {
				t.Errorf("shared = %q, want %q", types.Shared, tt.shared)
			}
		})
	}
}

func TestTypesReadsOnlyTheAppPaths(t *testing.T) {
	if _, err := source.Open("testdata/types").Types(source.TypeOptions{AppPaths: []string{"missing"}}); err == nil {
		t.Error("a missing app path didn't fail")
	}
	types, err := source.Open("testdata/types").Types(source.TypeOptions{AppPaths: []string{"models"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(types.Requests)+len(types.Events)+len(types.Channels) > 0 || types.Shared != "" {
		t.Errorf("limited to models, found %d requests, %d events, %d channels, and shared %q", len(types.Requests), len(types.Events), len(types.Channels), types.Shared)
	}
	if !slices.ContainsFunc(types.Decls, func(d source.Decl) bool { return d.Name == "Status" }) {
		t.Error("limited to models, the models' Status enum wasn't declared")
	}
}

func TestTypesSkipsWhatItIsToldTo(t *testing.T) {
	types, err := source.Open("testdata/types").Types(source.TypeOptions{SkipShared: true, SkipChannels: true, SkipEvents: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(types.Events)+len(types.Channels) > 0 || types.Shared != "" {
		t.Errorf("found %d events, %d channels, and shared %q", len(types.Events), len(types.Channels), types.Shared)
	}
	if slices.ContainsFunc(types.Decls, func(d source.Decl) bool { return d.ImportPath == "example.com/app/events" }) {
		t.Error("SkipEvents still declared an event's payload")
	}
}
