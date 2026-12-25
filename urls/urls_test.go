package urls

import (
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func generator() *Generator {
	routes := map[string]NamedRoute{
		"home":        {URI: "/"},
		"users.show":  {URI: "/users/{user}"},
		"archive":     {URI: "/archive/{year?}/{month?}"},
		"files":       {URI: "/files/{path...}"},
		"tenant.home": {URI: "/dashboard", Domain: "{account}.example.com"},
		"invoices":    {URI: "/invoices/{invoice}"},
	}

	return &Generator{
		Root: "http://localhost",
		Key:  "base64:2fl+Ktvkfl+Fuz4Qp/A75G2RTiWVA/ZoKZvp6fiiM10=",
		Lookup: func(name string) (NamedRoute, bool) {
			route, ok := routes[name]
			return route, ok
		},
		Now: func() time.Time { return time.Unix(1_900_000_000, 0) },
	}
}

func TestParamsListTheDomainsThenThePaths(t *testing.T) {
	route := NamedRoute{URI: "/users/{user:slug}/posts/{page?}/{path...}", Domain: "{account}.example.com"}

	if got, want := route.Params(), []string{"account", "user", "page", "path"}; !slices.Equal(got, want) {
		t.Errorf("Params() = %q, want %q", got, want)
	}
	if got := (NamedRoute{URI: "/"}).Params(); got != nil {
		t.Errorf("Params() of / = %q, want none", got)
	}
}

func TestRoute(t *testing.T) {
	tests := []struct {
		name   string
		params Params
		want   string
	}{
		{"home", nil, "http://localhost"},
		{"home", Params{"page": 2}, "http://localhost?page=2"},
		{"users.show", Params{"user": 7}, "http://localhost/users/7"},
		{"users.show", Params{"user": "a b/c", "tab": "posts"}, "http://localhost/users/a%20b%2Fc?tab=posts"},
		{"home", Params{"ids": []int{1, 2}}, "http://localhost?ids%5B%5D=1&ids%5B%5D=2"},
		{"home", Params{"ip": net.ParseIP("10.0.0.1")}, "http://localhost?ip=10.0.0.1"},
		{"archive", nil, "http://localhost/archive"},
		{"archive", Params{"year": 2026}, "http://localhost/archive/2026"},
		{"archive", Params{"year": 2026, "month": 11}, "http://localhost/archive/2026/11"},
		{"archive", Params{"year": nil, "tab": nil, "page": 2}, "http://localhost/archive?page=2"},
		{"files", Params{"path": "docs/read me.txt"}, "http://localhost/files/docs/read%20me.txt"},
		{"tenant.home", Params{"account": "Acme"}, "http://acme.example.com/dashboard"},
	}

	for _, test := range tests {
		got, err := generator().Route(test.name, test.params)
		if err != nil || got != test.want {
			t.Errorf("Route(%q, %v) = %q, %v, want %q", test.name, test.params, got, err, test.want)
		}
	}
}

func TestRouteReportsWhatIsMissing(t *testing.T) {
	for _, test := range []struct {
		name   string
		params Params
		want   string
	}{
		{"users.show", nil, `missing the "user" parameter`},
		{"users.show", Params{"user": ""}, `missing the "user" parameter`},
		{"users.show", Params{"user": nil}, `missing the "user" parameter`},
		{"files", nil, `missing the "path" parameter`},
		{"files", Params{"path": ""}, `missing the "path" parameter`},
		{"archive", Params{"month": 11}, `"month" is given, but "year" before it isn't`},
		{"tenant.home", Params{"account": "a.b"}, `the domain parameter "account" must be one host label`},
	} {
		if _, err := generator().Route(test.name, test.params); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("Route(%q, %v): err = %v, want %q", test.name, test.params, err, test.want)
		}
	}
	if _, err := generator().Route("nope"); err == nil || !strings.Contains(err.Error(), `no route is named "nope"`) {
		t.Errorf("an unknown route: err = %v", err)
	}
}

func TestSingleRouteParameter(t *testing.T) {
	g := generator()
	if got, err := g.Route("users.show", "a b/c"); err != nil || got != "http://localhost/users/a%20b%2Fc" {
		t.Errorf("single path parameter = %q, %v", got, err)
	}
	if got, err := g.Route("tenant.home", "Acme"); err != nil || got != "http://acme.example.com/dashboard" {
		t.Errorf("single domain parameter = %q, %v", got, err)
	}
	for _, route := range []string{"home", "archive"} {
		if _, err := g.Route(route, 7); err == nil {
			t.Errorf("%s accepted an unnamed value", route)
		}
	}
	want, err := g.TemporarySignedRoute("invoices", time.Hour, "invoice", 42)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := g.TemporarySignedRoute("invoices", time.Hour, 42); err != nil || got != want {
		t.Errorf("signed route = %q, %v, want %q", got, err, want)
	}
}

func TestRouteTakesParametersInPairs(t *testing.T) {
	got, err := generator().Route("users.show", "user", 7, "tab", "posts")
	if want := "http://localhost/users/7?tab=posts"; err != nil || got != want {
		t.Errorf("Route with pairs = %q, %v, want %q", got, err, want)
	}
	if got, err := generator().Route("home"); err != nil || got != "http://localhost" {
		t.Errorf("Route without parameters = %q, %v", got, err)
	}

	for _, params := range [][]any{{"user", 7, "tab"}, {7, "user"}} {
		if _, err := generator().Route("users.show", params...); err == nil || !strings.Contains(err.Error(), "pairs") && !strings.Contains(err.Error(), "isn't a string") {
			t.Errorf("Route(%v): err = %v, want a complaint about the pairs", params, err)
		}
	}
}

func TestDomainRoutesKeepTheRootsSchemeAndPort(t *testing.T) {
	for root, want := range map[string]string{
		"https://localhost:8443": "https://acme.example.com:8443/dashboard",
		"http://[::1]:8000":      "http://acme.example.com:8000/dashboard",
		"http://[::1]":           "http://acme.example.com/dashboard",
		"HTTPS://Localhost:443/": "https://acme.example.com/dashboard",
	} {
		got, err := generator().WithRoot(root).Route("tenant.home", Params{"account": "acme"})
		if err != nil || got != want {
			t.Errorf("Route from %s = %q, %v, want %q", root, got, err, want)
		}
	}
}

func TestToKeepsFullURLs(t *testing.T) {
	g := generator().WithRoot("HTTPS://Example.com:443/")

	if got := g.To("posts/1"); got != "https://example.com/posts/1" {
		t.Errorf("To = %q", got)
	}
	if got := g.To("/login?next=https://example.com/billing"); got != "https://example.com/login?next=https://example.com/billing" {
		t.Errorf("To of a path with a URL in its query = %q", got)
	}
	for _, link := range []string{"https://laravel.com/docs", "mailto:taylor@laravel.com", "//cdn.example.com/app.js", "#comments"} {
		if got := g.To(link); got != link {
			t.Errorf("To(%q) = %q, want it unchanged", link, got)
		}
	}
}
