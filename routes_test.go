package laravel_test

import (
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

func TestBareRoutesRunNeitherMiddlewareGroup(t *testing.T) {
	r := routes()
	r.Bare = func(route *routing.Router, _ *config.Config) {
		route.Post("/webhooks/stripe", recall)
	}
	client := laraveltest.New(t, laravel.Options{Routes: r}).WithHeader("Sec-Fetch-Site", "cross-site")

	client.Post("/webhooks/stripe", nil).AssertOK().AssertSee("no session").AssertHeaderMissing("Set-Cookie")
	client.Post("/api/webhooks/stripe", nil).AssertNotFound()
}

func TestClientRouteHelpers(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/posts/{post}", func(r *web.Request) *web.Response {
					return web.Text("post:" + r.PathValue("post"))
				}).Name("posts.show")
				route.Middleware(middleware.ValidateSignature{}).
					Get("/unsubscribe/{user}", func(r *web.Request) *web.Response {
						return web.Text("unsubscribed:" + r.PathValue("user"))
					}).Name("unsubscribe")
				route.Middleware(middleware.ValidateSignature{}).
					Get("/invite/{code}", func(r *web.Request) *web.Response {
						return web.Text("invited:" + r.PathValue("code"))
					}).Name("invite")
			},
		},
	})

	client.Get(client.Route("posts.show", "post", 42)).AssertOK().AssertSee("post:42")
	client.Get(client.SignedRoute("unsubscribe", "user", 7)).AssertOK().AssertSee("unsubscribed:7")
	client.Get(client.TemporarySignedRoute("invite", time.Hour, "code", "abc")).AssertOK().AssertSee("invited:abc")
}

func TestFailReturnsForbiddenForInvalidAndExpiredSignatures(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/unsubscribe", func(r *web.Request) *web.Response {
					if err := urls.Verify(r, r.URL); err != nil {
						return web.Fail(err)
					}

					return web.NoContent()
				}).Name("unsubscribe")
			},
		},
	})

	client.Get(client.SignedRoute("unsubscribe")).AssertNoContent()
	client.Get("/unsubscribe").AssertForbidden().AssertError(urls.ErrInvalidSignature)
	client.Get(client.TemporarySignedRoute("unsubscribe", -time.Minute)).AssertForbidden().AssertError(urls.ErrExpired)
}

func TestPathInt64AndCookieValue(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/items/{id}", func(r *web.Request) *web.Response {
					id, err := r.PathInt("id")
					if err != nil {
						return web.Fail(err)
					}
					return web.JSON(map[string]any{
						"id":    id,
						"theme": r.CookieValue("theme"),
						"empty": r.CookieValue("missing"),
					})
				})
			},
		},
	})

	const bigID int64 = 1<<40 + 42
	client.WithCookie("theme", "dark").Get("/items/" + strconv.FormatInt(bigID, 10)).
		AssertOK().
		AssertJSON(map[string]any{
			"id":    bigID,
			"theme": "dark",
			"empty": "",
		})
}
