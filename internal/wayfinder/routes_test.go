package wayfinder

import (
	"slices"
	"testing"

	"go.laravel.com/web"

	"go.laravel.com/internal/wayfinder/source"
)

func TestConvert(t *testing.T) {
	routes := Convert([]web.Route{
		{URI: "/files/{path...}", Methods: []string{"GET", "HEAD"}, Handler: "app/handlers/files.(*Store).HTMLPage"},
		{URI: "/docs/{page?}/", Name: "docs.", Handler: "app/handlers/docs.show"},
		{URI: "/{fallback...}", Name: "", Handler: "app/routes.Web.func3"},
		{URI: "/hook", Handler: "app/routes.Web.func2.1"},
		{URI: "/pages", Methods: []string{"GET"}, Handler: "app/handlers.Pages.Index"},
		{URI: "/raw", Handler: "http.HandlerFunc", Standard: true},
	}, "http://localhost", source.Open(t.TempDir()))

	if len(routes) != 5 {
		t.Fatalf("convert kept %d routes, want 5 without the fallback", len(routes))
	}

	files := routes[0]
	if files.Namespace != "app.handlers.files.Store" || files.Method != "htmlPage" || files.URI != "/files/{path}" {
		t.Errorf("files = %s %s %s, want app.handlers.files.Store htmlPage /files/{path}", files.Namespace, files.Method, files.URI)
	}
	if !slices.Equal(files.Verbs, toVerbs([]string{"get", "head"})) {
		t.Errorf("files verbs = %v", files.Verbs)
	}

	docs := routes[1]
	if docs.Namespace != "" || docs.Name != "" || docs.URI != "/docs/{page?}" {
		t.Errorf("docs = %q %q %q, want no action, no name, and /docs/{page?}", docs.Namespace, docs.Name, docs.URI)
	}
	if len(docs.Parameters) != 1 || !docs.Parameters[0].Optional {
		t.Errorf("docs parameters = %+v, want one optional page", docs.Parameters)
	}

	hook := routes[2]
	if hook.Namespace != "" || hook.Controller != `\Closure` || !slices.Equal(hook.Verbs, toVerbs(anyMethod)) {
		t.Errorf("hook = %q %q %v, want a closure answering every verb", hook.Namespace, hook.Controller, hook.Verbs)
	}

	if pages := routes[3]; pages.Namespace != "app.handlers.Pages" || pages.Method != "index" {
		t.Errorf("pages = %q %q, want app.handlers.Pages index", pages.Namespace, pages.Method)
	}
	if raw := routes[4]; raw.Namespace != "" || raw.Controller != `\Closure` {
		t.Errorf("raw = %q %q, want no action for a standard handler", raw.Namespace, raw.Controller)
	}
}

func TestLowerCamel(t *testing.T) {
	for name, want := range map[string]string{
		"Show":     "show",
		"HTMLPage": "htmlPage",
		"HTML":     "html",
		"ID":       "id",
		"X":        "x",
		"UserID":   "userID",
		"URLs":     "urls",
		"IDs":      "ids",
	} {
		if got := lowerCamel(name); got != want {
			t.Errorf("lowerCamel(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestURLPath(t *testing.T) {
	for appURL, want := range map[string]string{
		"http://localhost":        "",
		"https://example.com/":    "",
		"https://example.com/a/b": "/a/b",
		"//example.com/app/":      "/app",
	} {
		if got := urlPath(appURL); got != want {
			t.Errorf("urlPath(%q) = %q, want %q", appURL, got, want)
		}
	}
}

func TestConvertAddsTheAppURLPortToDomains(t *testing.T) {
	routes := Convert([]web.Route{
		{Domain: "{team}.example.test", URI: "/home", Methods: []string{"GET"}, Handler: "app/routes.Web.func1"},
		{Domain: "api.example.test:9000", URI: "/ping", Methods: []string{"GET"}, Handler: "app/routes.Web.func2"},
	}, "http://localhost:8000", source.Open(t.TempDir()))

	if got, want := routes[0].URI, "//{team}.example.test:8000/home"; got != want {
		t.Errorf("URI = %q, want %q", got, want)
	}
	if got, want := routes[1].URI, "//api.example.test:9000/ping"; got != want {
		t.Errorf("URI with its own port = %q, want %q", got, want)
	}
}

func TestConvertListsDomainRoutesFirst(t *testing.T) {
	routes := Convert([]web.Route{
		{URI: "/a", Name: "a"},
		{URI: "/b", Name: "b", Domain: "{team}.example.com"},
		{URI: "/c", Name: "c"},
		{URI: "/d", Name: "d", Domain: "admin.example.com"},
	}, "http://localhost", source.Open(t.TempDir()))

	var names []string
	for _, route := range routes {
		names = append(names, route.Name)
	}
	if want := []string{"b", "d", "a", "c"}; !slices.Equal(names, want) {
		t.Errorf("convert ordered %v, want %v", names, want)
	}
}

func TestVerbsAppendHeadLikeLaravel(t *testing.T) {
	for _, tt := range []struct{ methods, want []string }{
		{[]string{"GET", "HEAD"}, []string{"get", "head"}},
		// The router lists Match(GET, POST) and Match(GET, HEAD, POST) alike.
		{[]string{"GET", "HEAD", "POST"}, []string{"get", "post", "head"}},
		{[]string{"POST", "GET", "HEAD", "PUT"}, []string{"post", "get", "put", "head"}},
		{[]string{"HEAD", "GET"}, []string{"head", "get"}},
		{[]string{"DELETE"}, []string{"delete"}},
	} {
		if got := verbs(tt.methods); !slices.Equal(got, toVerbs(tt.want)) {
			t.Errorf("verbs(%v) = %v, want %v", tt.methods, got, tt.want)
		}
	}
}
