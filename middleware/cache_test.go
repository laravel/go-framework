package middleware_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestCacheControlIsBuiltFromTheSettings(t *testing.T) {
	for _, test := range []struct {
		cache middleware.CacheHeaders
		want  string
	}{
		{middleware.CacheHeaders{Public: true, MaxAge: time.Hour}, "public, max-age=3600"},
		{middleware.CacheHeaders{Public: true, Private: true, MustRevalidate: true}, "private, must-revalidate"},
		{middleware.CacheHeaders{NoCache: true, NoStore: true}, "no-cache, no-store"},
		{
			middleware.CacheHeaders{Public: true, MaxAge: time.Minute, SharedMaxAge: 10 * time.Minute, Immutable: true},
			"public, max-age=60, s-maxage=600, immutable",
		},
	} {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/pricing", text("plans")).Middleware(test.cache)
		})

		client.Get("/pricing").AssertOK().AssertHeader("Cache-Control", test.want)
	}
}

func TestOnlySuccessfulReadsAreCached(t *testing.T) {
	client := serve(t, settings(), func(route *routing.Router) {
		route.Middleware(middleware.CacheHeaders{Public: true, MaxAge: time.Hour, ETag: true}).Group(func(route *routing.Router) {
			route.Get("/pricing", text("plans"))
			route.Post("/pricing", text("saved"))
			route.Get("/missing", func(*web.Request) *web.Response {
				return web.Abort(http.StatusNotFound)
			})
			route.Get("/moved", func(*web.Request) *web.Response {
				return web.Redirect("/pricing")
			})
			route.Get("/private", func(*web.Request) *web.Response {
				return web.Text("account").WithHeader("Cache-Control", "private")
			})
		})
	})
	client = client.WithoutRedirects()

	client.Head("/pricing").AssertHeader("Cache-Control", "public, max-age=3600")
	client.Post("/pricing", nil).AssertOK().AssertHeaderMissing("Cache-Control").AssertHeaderMissing("ETag")
	client.Get("/missing").AssertNotFound().AssertHeaderMissing("Cache-Control")
	client.Get("/moved").AssertRedirect("/pricing").AssertHeaderMissing("Cache-Control").AssertHeaderMissing("ETag")
	client.Get("/private").AssertHeader("Cache-Control", "private")
}

func TestAnETagAnswersARepeatedReadWithA304(t *testing.T) {
	body := "plans"
	client := serve(t, settings(), func(route *routing.Router) {
		route.Get("/pricing", func(*web.Request) *web.Response {
			return web.Text(body)
		}).Middleware(middleware.CacheHeaders{ETag: true})

		route.Get("/large", text(strings.Repeat("a", 1<<20+1))).Middleware(middleware.CacheHeaders{ETag: true})
		route.Get("/plain", text("plans")).Middleware(middleware.CacheHeaders{Public: true})
		route.Get("/versioned", func(*web.Request) *web.Response {
			return web.Text("plans").WithHeader("ETag", `W/"v7"`)
		}).Middleware(middleware.CacheHeaders{ETag: true})
	})

	etag := client.Get("/pricing").AssertOK().AssertSee("plans").Header.Get("ETag")
	if len(etag) != 34 || etag[0] != '"' || etag[33] != '"' {
		t.Fatalf("ETag = %s, want 32 hex digits in quotes", etag)
	}

	for _, sent := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		res := client.WithHeader("If-None-Match", sent).Get("/pricing")
		res.AssertStatus(http.StatusNotModified).AssertHeader("ETag", etag).AssertHeaderMissing("Content-Type")
		if res.Body != "" {
			t.Errorf("If-None-Match: %s got the body %q with its 304", sent, res.Body)
		}
	}
	client.WithHeader("If-None-Match", `"other"`).Get("/pricing").AssertOK().AssertSee("plans")

	body = "new plans"
	changed := client.WithHeader("If-None-Match", etag).Get("/pricing").AssertOK().AssertSee("new plans")
	if changed.Header.Get("ETag") == etag {
		t.Error("a changed body kept its ETag")
	}

	client.Get("/large").AssertOK().AssertHeaderMissing("ETag")
	client.Get("/plain").AssertOK().AssertHeaderMissing("ETag")

	for _, sent := range []string{`W/"v7"`, `"v7"`} {
		client.WithHeader("If-None-Match", sent).Get("/versioned").
			AssertStatus(http.StatusNotModified).
			AssertHeader("ETag", `W/"v7"`)
	}
	client.WithHeader("If-None-Match", `"v6"`).Get("/versioned").AssertOK().AssertSee("plans")
}
