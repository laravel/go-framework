package laravel_test

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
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

type routeGroupsCommand struct{}

func (routeGroupsCommand) Name() string        { return "route:groups" }
func (routeGroupsCommand) Description() string { return "List each route's group" }
func (routeGroupsCommand) Run(ctx context.Context, c *console.Console) error {
	for _, route := range laravel.RoutesOf(ctx) {
		c.Line(route.URI + " " + cmp.Or(route.Group, "-"))
	}

	return nil
}

func groupedRoutes() laravel.Routes {
	return laravel.Routes{
		Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/about", recall)
		},
		API: func(route *routing.Router, _ *config.Config) {
			route.Get("/users", recall)
			route.Prefix("/admin").Get("/stats", recall)
		},
		Bare: func(route *routing.Router, _ *config.Config) {
			route.Get("/hooks", func(r *web.Request) *web.Response {
				var groups []string
				for _, route := range laravel.RoutesOf(r) {
					if route.URI == "/hooks" || route.URI == "/api/users" {
						groups = append(groups, route.URI+"="+route.Group)
					}
				}
				return web.Text(strings.Join(groups, ","))
			})
		},
	}
}

func TestRoutesBelongToTheirGroup(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes:   groupedRoutes(),
		Commands: []laravel.Command{routeGroupsCommand{}},
	})

	client.Command("route:groups").AssertSuccessful().
		AssertOutputContains("/about web").
		AssertOutputContains("/api/users api").
		AssertOutputContains("/api/admin/stats api").
		AssertOutputContains("/hooks -")
}

func TestAHandlerReadsTheRoutesWhileHandlingARequest(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Routes: groupedRoutes()})

	client.Get("/hooks").AssertOK().AssertSee("/api/users=api,/hooks=")
}

func TestRoutesOfPanicsWithoutAnApplication(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("RoutesOf(context.Background()) did not panic")
		}
	}()

	laravel.RoutesOf(context.Background())
}
