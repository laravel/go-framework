package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"testing"
	"time"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func api(route *routing.Router) {
	route.Get("/api/users", text("users"))
	route.Delete("/api/users/{user}", func(*web.Request) *web.Response {
		return web.NoContent()
	})
	route.Get("/dashboard", text("dashboard"))
}

// preflight sends the request a browser makes before method reaches path
// from origin with the given request headers.
func preflight(client *webtest.Client, origin, method, path, headers string) *webtest.Response {
	request := httptest.NewRequest(http.MethodOptions, path, nil)
	request.Header.Set("Origin", origin)
	request.Header.Set("Access-Control-Request-Method", method)
	if headers != "" {
		request.Header.Set("Access-Control-Request-Headers", headers)
	}

	return client.Do(request)
}

func TestEveryOriginMayCallTheAPIByDefault(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{})
	spa := client.WithHeader("Origin", "https://spa.test")

	spa.Get("/api/users").AssertOK().AssertSee("users").AssertHeader("Access-Control-Allow-Origin", "*")
	spa.Get("/dashboard").AssertOK().AssertHeaderMissing("Access-Control-Allow-Origin")
	client.Get("/api/users").AssertOK().AssertHeaderMissing("Access-Control-Allow-Origin")
}

func TestAPreflightIsAnsweredWithoutARoute(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{MaxAge: time.Hour})

	preflight(client, "https://spa.test", http.MethodDelete, "/api/users/7", "x-xsrf-token, content-type").
		AssertNoContent().
		AssertHeader("Access-Control-Allow-Origin", "*").
		AssertHeader("Access-Control-Allow-Methods", http.MethodDelete).
		AssertHeader("Access-Control-Allow-Headers", "x-xsrf-token, content-type").
		AssertHeader("Access-Control-Max-Age", "3600")

	preflight(client, "https://spa.test", http.MethodGet, "/dashboard", "").
		AssertHeaderMissing("Access-Control-Allow-Origin")
}

func TestOnlyTheAllowedOriginsMethodsAndHeadersPass(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{
		AllowedOrigins: []string{"https://spa.test", "https://*.example.com"},
		AllowedMethods: []string{http.MethodGet},
		AllowedHeaders: []string{"Content-Type"},
		ExposedHeaders: []string{"X-Total"},
	})

	client.WithHeader("Origin", "https://spa.test").Get("/api/users").
		AssertHeader("Access-Control-Allow-Origin", "https://spa.test").
		AssertHeader("Access-Control-Expose-Headers", "X-Total")
	client.WithHeader("Origin", "https://eu.example.com").Get("/api/users").
		AssertHeader("Access-Control-Allow-Origin", "https://eu.example.com")
	client.WithHeader("Origin", "https://evil.test").Get("/api/users").
		AssertHeaderMissing("Access-Control-Allow-Origin")

	preflight(client, "https://spa.test", http.MethodGet, "/api/users", "content-type").
		AssertHeader("Access-Control-Allow-Origin", "https://spa.test")
	preflight(client, "https://spa.test", http.MethodDelete, "/api/users/7", "").
		AssertHeaderMissing("Access-Control-Allow-Origin")
	preflight(client, "https://spa.test", http.MethodGet, "/api/users", "x-secret").
		AssertHeaderMissing("Access-Control-Allow-Origin")
}

func TestOriginsMayMatchAPattern(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{
		AllowedOrigins:        []string{"https://app.example.com"},
		AllowedOriginPatterns: []*regexp.Regexp{regexp.MustCompile(`^https://pr-\d+\.preview\.example\.com$`)},
		AllowCredentials:      true,
	})

	for _, origin := range []string{"https://app.example.com", "https://pr-42.preview.example.com"} {
		client.WithHeader("Origin", origin).Get("/api/users").
			AssertHeader("Access-Control-Allow-Origin", origin).
			AssertHeader("Access-Control-Allow-Credentials", "true")
		preflight(client, origin, http.MethodDelete, "/api/users/7", "").
			AssertHeader("Access-Control-Allow-Origin", origin)
	}
	for _, origin := range []string{"https://pr-x.preview.example.com", "https://pr-42.preview.example.com.evil.test", "https://evil.test"} {
		client.WithHeader("Origin", origin).Get("/api/users").AssertHeaderMissing("Access-Control-Allow-Origin")
	}
}

func TestCredentialsNameTheOrigin(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{AllowCredentials: true})

	client.WithHeader("Origin", "https://spa.test").Get("/api/users").
		AssertHeader("Access-Control-Allow-Origin", "https://spa.test").
		AssertHeader("Access-Control-Allow-Credentials", "true")
}

func TestOtherPathsCanBeOpened(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{Paths: []string{"dashboard"}})
	spa := client.WithHeader("Origin", "https://spa.test")

	spa.Get("/dashboard").AssertHeader("Access-Control-Allow-Origin", "*")
	spa.Get("/api/users").AssertHeaderMissing("Access-Control-Allow-Origin")
}

func TestARouteErrorStillCarriesTheHeaders(t *testing.T) {
	client := serve(t, settings(), api, middleware.HandleCORS{})

	client.WithHeader("Origin", "https://spa.test").Get("/api/missing").
		AssertNotFound().
		AssertHeader("Access-Control-Allow-Origin", "*")
}

func TestTheHandlersHeadersAreKeptWithTheCORSHeaders(t *testing.T) {
	client := serve(t, settings(), func(route *routing.Router) {
		route.Get("/api/users", func(*web.Request) *web.Response {
			return web.Text("users").WithHeader("Vary", "Accept").WithHeader("Access-Control-Allow-Origin", "https://own.test")
		})
	}, middleware.HandleCORS{})

	res := client.WithHeader("Origin", "https://spa.test").Get("/api/users").AssertOK().AssertSee("users")
	if vary := res.Header.Values("Vary"); !slices.Equal(vary, []string{"Origin", "Accept"}) {
		t.Errorf("Vary is %q, want [Origin Accept]", vary)
	}
	res.AssertHeader("Access-Control-Allow-Origin", "https://own.test")
}
