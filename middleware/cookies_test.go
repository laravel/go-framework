package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

// themes registers a route that sets the theme cookie and one that reads it
// back, both behind m.
func themes(m middleware.EncryptCookies) func(route *routing.Router) {
	return func(route *routing.Router) {
		route = route.Middleware(m)

		route.Post("/theme", func(r *web.Request) *web.Response {
			return web.NoContent().
				WithCookie(cookie.Forever("theme", "dark; mode")).
				WithCookie(cookie.Session("locale", "fr"))
		})
		route.Get("/theme", func(r *web.Request) *web.Response {
			theme, err := r.Cookie("theme")
			if err != nil {
				return web.Text("none")
			}

			return web.Text(theme.Value)
		})
	}
}

// sent returns the value of a cookie as the response's header carries it.
func sent(res *webtest.Response, name string) string {
	for _, header := range res.Header.Values("Set-Cookie") {
		if value, ok := strings.CutPrefix(header, name+"="); ok {
			value, _, _ = strings.Cut(value, ";")

			return value
		}
	}

	return ""
}

func TestCookiesAreEncryptedOnTheWayOutAndDecryptedOnTheWayIn(t *testing.T) {
	client := serve(t, settings(), themes(middleware.EncryptCookies{Except: []string{"locale"}}))

	res := client.Post("/theme", nil).AssertCookie("theme", "dark; mode").AssertCookie("locale", "fr")

	if theme := sent(res, "theme"); strings.Contains(theme, "dark") || len(theme) < 100 {
		t.Errorf("the theme cookie was sent as %q, want it encrypted", theme)
	}
	if locale := sent(res, "locale"); locale != "fr" {
		t.Errorf("the excepted locale cookie was sent as %q, want fr", locale)
	}

	client.Get("/theme").AssertSee("dark; mode")
}

func TestCookiesThatDoNotDecryptAreDropped(t *testing.T) {
	client := serve(t, settings(), themes(middleware.EncryptCookies{}))
	res := client.Post("/theme", nil)

	for name, value := range map[string]string{
		"plain text":             "light",
		"another cookie's value": sent(res, "locale"),
		"a changed value":        "x" + sent(res, "theme"),
	} {
		request := httptest.NewRequest(http.MethodGet, "/theme", nil)
		request.AddCookie(&http.Cookie{Name: "theme", Value: value})

		if res := client.Do(request); res.Body != "none" {
			t.Errorf("%s was read as %q, want it dropped", name, res.Body)
		}
	}
}

func TestATestClientsPlainCookiesAreReadAsSent(t *testing.T) {
	client := serve(t, settings(), themes(middleware.EncryptCookies{}))

	client.WithCookie("theme", "light; mode").Get("/theme").AssertSee("light; mode")
}

func TestEncryptingCookiesNeedsAnApplicationKey(t *testing.T) {
	cfg := settings()
	cfg.App.Key = ""

	serve(t, cfg, themes(middleware.EncryptCookies{})).Get("/theme").AssertStatus(http.StatusInternalServerError)
}

func TestAnEncryptedCookieTooLargeForBrowsersFails(t *testing.T) {
	cfg := settings()
	cfg.App.Debug = true
	preferences := func(route *routing.Router) {
		route.Middleware(middleware.EncryptCookies{}).Post("/preferences", func(r *web.Request) *web.Response {
			return web.NoContent().WithCookie(cookie.Session("preferences", strings.Repeat("x", 3000)))
		})
	}
	client := serve(t, cfg, preferences)

	client.Post("/preferences", nil).
		AssertStatus(http.StatusInternalServerError).
		AssertSee("the preferences cookie is")

	cfg.App.Debug = false
	cfg.App.Env = config.Production
	client.Post("/preferences", nil).AssertNoContent()
}
