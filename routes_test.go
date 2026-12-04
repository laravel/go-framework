package laravel_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/middleware"
	"go.laravel.com/rate"
	"go.laravel.com/routing"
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

func TestDotSegmentParametersRouteBackToTheirRoute(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/posts/{post}", func(r *web.Request) *web.Response {
					return web.Text("post:" + r.PathValue("post"))
				}).Name("posts.show")
				route.Get("/files/{path...}", func(r *web.Request) *web.Response {
					return web.Text("file:" + r.PathValue("path"))
				}).Name("files")
				route.Middleware(middleware.ValidateSignature{}).
					Get("/unsubscribe/{user}", func(r *web.Request) *web.Response {
						return web.Text("unsubscribed:" + r.PathValue("user"))
					}).Name("unsubscribe")
			},
		},
	})

	client.Get(client.Route("posts.show", "post", "..")).AssertOK().AssertSee("post:..")
	client.Get(client.Route("posts.show", "post", ".")).AssertOK().AssertSee("post:.")
	client.Get(client.Route("files", "path", "../../admin")).AssertOK().AssertSee("file:../../admin")
	client.Get(client.SignedRoute("unsubscribe", "user", "..")).AssertOK().AssertSee("unsubscribed:..")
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

func TestThrottleHelpers(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Middleware(middleware.ThrottlePerMinute(2).WithBucket("exports")).
					Get("/exports", func(*web.Request) *web.Response { return web.Text("ok") })
				route.Middleware(middleware.ThrottlePer(1, time.Minute).WithKey("team:9")).
					Get("/team-key", func(*web.Request) *web.Response { return web.Text("ok") })
				route.Middleware(middleware.ThrottlePerHour(1).WithBucket("global-op").Globally()).
					Get("/global-op", func(*web.Request) *web.Response { return web.Text("ok") })
				route.Middleware(middleware.ThrottlePerSecond(10).WithLimits(rate.PerDay(1)).WithBucket("combo")).
					Get("/combo", func(*web.Request) *web.Response { return web.Text("ok") })
			},
		},
	})

	client.Get("/api/exports").AssertOK()
	client.Get("/api/exports").AssertOK()
	client.Get("/api/exports").AssertStatus(http.StatusTooManyRequests)

	client.Get("/api/team-key").AssertOK()
	client.WithHeader("X-Forwarded-For", "198.51.100.7").Get("/api/team-key").AssertStatus(http.StatusTooManyRequests)

	client.Get("/api/global-op").AssertOK()
	client.Get("/api/global-op").AssertStatus(http.StatusTooManyRequests)

	client.Get("/api/combo").AssertOK()
	client.Get("/api/combo").AssertStatus(http.StatusTooManyRequests)
}
