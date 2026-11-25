package middleware_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestSecurityHeadersReachEveryResponseAndKeepTheResponsesOwn(t *testing.T) {
	public := t.TempDir()
	if err := os.WriteFile(filepath.Join(public, "robots.txt"), []byte("User-agent: *"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := serve(t, settings(), func(route *routing.Router) {
		route.Static(public)
		route.Get("/", text("home"))
		route.Get("/widget", func(*web.Request) *web.Response {
			return web.Text("widget").WithHeader("X-Frame-Options", "ALLOWALL")
		})
		route.Get("/missing", func(*web.Request) *web.Response { return web.Abort(http.StatusNotFound) })
	}, middleware.SecurityHeaders{})

	for _, path := range []string{"/", "/missing", "/nowhere", "/robots.txt"} {
		client.Get(path).
			AssertHeader("X-Frame-Options", "SAMEORIGIN").
			AssertHeader("X-Content-Type-Options", "nosniff")
	}

	client.Get("/widget").
		AssertHeader("X-Frame-Options", "ALLOWALL").
		AssertHeader("X-Content-Type-Options", "nosniff")
}
