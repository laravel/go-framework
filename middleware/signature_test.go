package middleware_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/urls"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

// unsubscribing returns a client for an unsubscribe route behind validate,
// with a route for each kind of link to it.
func unsubscribing(t *testing.T, validate middleware.ValidateSignature) *webtest.Client {
	return serve(t, settings(), func(route *routing.Router) {
		route.Get("/unsubscribe/{user}", text("unsubscribed")).Name("unsubscribe").Middleware(validate)

		route.Get("/link", func(r *web.Request) *web.Response {
			link, err := urls.SignedRoute(r, "unsubscribe", "user", 7)
			if err != nil {
				return web.Fail(err)
			}

			return web.Text(link)
		})
		route.Get("/expired", func(r *web.Request) *web.Response {
			link, err := urls.TemporarySignedRoute(r, "unsubscribe", -time.Minute, "user", 7)
			if err != nil {
				return web.Fail(err)
			}

			return web.Text(link)
		})
	})
}

func get(client *webtest.Client, link string) *webtest.Response {
	return client.Do(httptest.NewRequest(http.MethodGet, link, nil))
}

func TestOnlySignedURLsReachTheRoute(t *testing.T) {
	client := unsubscribing(t, middleware.ValidateSignature{})
	link := client.Get("/link").AssertOK().Body

	get(client, link).AssertOK().AssertSee("unsubscribed")
	get(client, "/unsubscribe/7").AssertForbidden().AssertSee("Invalid signature.")
	get(client, link+"0").AssertForbidden().AssertSee("Invalid signature.")
	get(client, link+"&utm_source=mail").AssertForbidden()

	expired := client.Get("/expired").AssertOK().Body
	get(client, expired).AssertForbidden().AssertSee("This link has expired.")
}

func TestSignedURLsNeedAnApplicationKey(t *testing.T) {
	cfg := settings()
	cfg.App.Key = ""
	client := serve(t, cfg, func(route *routing.Router) {
		route.Get("/unsubscribe/{user}", text("unsubscribed")).Name("unsubscribe").Middleware(middleware.ValidateSignature{})
	})

	keyless := hmac.New(sha256.New, nil)
	keyless.Write([]byte("http://example.com/unsubscribe/7"))
	forged := "http://example.com/unsubscribe/7?signature=" + hex.EncodeToString(keyless.Sum(nil))

	get(client, forged).AssertStatus(http.StatusInternalServerError)
}

func TestIgnoredParametersMayChange(t *testing.T) {
	client := unsubscribing(t, middleware.ValidateSignature{Ignore: []string{"utm_source"}})
	link := client.Get("/link").AssertOK().Body

	get(client, link+"&utm_source=mail").AssertOK()
	get(client, link+"&user=8").AssertForbidden()
}
