package laravel_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/feature"
	"go.laravel.com/inertia"
	"go.laravel.com/internal/testviews"
	"go.laravel.com/laraveltest"
	"go.laravel.com/middleware"
	"go.laravel.com/rate"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type ergoForm struct {
	Title string `json:"title"`
}

func (ergoForm) Rules() validation.Rules {
	return validation.Rules{"title": {rule.Required}}
}

func TestErgonomicsWithErrorsOnRedirectAndInvalidErrors(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/custom-error-dest", func(r *web.Request) *web.Response {
					return web.JSON(r.Session().ErrorBags())
				})
				route.Post("/custom-redirect", func(r *web.Request) *web.Response {
					if _, err := r.Validate[ergoForm](); err != nil {
						if invalid, ok := errors.AsType[*web.InputError](err); ok {
							return web.Redirect("/custom-error-dest").WithErrors(invalid)
						}
						return web.Fail(err)
					}
					return web.NoContent()
				})
				route.Post("/multi-invalid", func(r *web.Request) *web.Response {
					var errs validation.Errors
					errs.Add("email", "The email is blocked.")
					errs.Add("coupon", "The coupon expired.")
					return web.InvalidErrors(errs)
				})
			},
			API: func(route *routing.Router, _ *config.Config) {
				route.Post("/multi-invalid", func(r *web.Request) *web.Response {
					var errs validation.Errors
					errs.Add("email", "The email is blocked.")
					errs.Add("coupon", "The coupon expired.")
					return web.InvalidErrors(errs)
				})
			},
		},
	})

	client.WithoutRedirects().Post("/custom-redirect", url.Values{}).
		AssertRedirect("/custom-error-dest").
		AssertInvalid("title")

	client.Get("/custom-error-dest").AssertOK().AssertJSON(map[string]any{
		"default": map[string]any{
			"title": []string{"The title field is required."},
		},
	})

	client.PostJSON("/api/multi-invalid", map[string]any{}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.email", []string{"The email is blocked."}).
		AssertJSONPath("errors.coupon", []string{"The coupon expired."})
}

func TestErgonomicsPathInt64AndCookieValue(t *testing.T) {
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

func TestErgonomicsThrottleHelpers(t *testing.T) {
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

type ergoUser struct {
	ID            int64
	Email         string
	Password      string
	RememberToken string
	Admin         bool
}

func (u *ergoUser) AuthID() string       { return strconv.FormatInt(u.ID, 10) }
func (u *ergoUser) FeatureScope() string { return feature.KeyOf("User", u.ID) }

type ergoUsers map[string]*ergoUser

func (u ergoUsers) Find(_ context.Context, id string) (*ergoUser, error)               { return u[id], nil }
func (u ergoUsers) FindForLogin(_ context.Context, _ string) (*ergoUser, error)        { return nil, nil }
func (u ergoUsers) UpdatePassword(_ context.Context, _ *ergoUser, _ string) error      { return nil }
func (u ergoUsers) UpdateRememberToken(_ context.Context, _ *ergoUser, _ string) error { return nil }

func TestErgonomicsRequireFeatureDefaultScopesAndRedirectIntendedRoute(t *testing.T) {
	globalFlag := feature.Define("ergo-global", func(context.Context, feature.Global) (bool, error) {
		return true, nil
	})
	userFlag := feature.Define("ergo-beta", func(_ context.Context, u *ergoUser) (bool, error) {
		return u != nil && u.Admin, nil
	})
	admin := &ergoUser{ID: 1, Email: "admin@example.com", Admin: true}
	guestUser := &ergoUser{ID: 2, Email: "member@example.com", Admin: false}
	store := feature.NewMemoryStore()

	client := laraveltest.New(t, laravel.Options{
		Features:     []feature.Definition{globalFlag, userFlag},
		FeatureStore: store,
		Users:        []laravel.UserProvider{laravel.Users[ergoUser](ergoUsers{"1": admin, "2": guestUser})},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[ergoUser]{})
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/login", func(*web.Request) *web.Response { return web.Text("login") }).Name("login")
				route.Get("/dashboard", func(*web.Request) *web.Response { return web.Text("dash") }).Name("dashboard")
				route.Get("/teams/{team}", func(r *web.Request) *web.Response {
					return web.Text("team:" + r.PathValue("team"))
				}).Name("teams.show")
				route.Get("/secret", func(*web.Request) *web.Response { return web.Text("secret") }).
					Middleware(auth.Authenticate{})
				route.Post("/sign-in", func(r *web.Request) *web.Response {
					if err := auth.Login(r, admin, false); err != nil {
						return web.Fail(err)
					}
					if team := r.URL.Query().Get("team"); team != "" {
						return auth.RedirectIntendedRoute("teams.show", "team", team)
					}
					return auth.RedirectIntendedRoute("dashboard")
				})
				route.Middleware(middleware.RequireFeature(globalFlag)).
					Get("/global-feature", func(*web.Request) *web.Response { return web.Text("global-ok") })
				route.Middleware(middleware.RequireFeature(userFlag).Otherwise(func(*web.Request) *web.Response {
					return web.Redirect("/upgrade")
				})).Get("/beta", func(*web.Request) *web.Response { return web.Text("beta-ok") })
			},
		},
	})

	// Global flag works without .For(...)
	client.Get("/global-feature").AssertOK().AssertSee("global-ok")

	// User flag automatically uses signed-in user (nil for guest -> fallback redirect)
	client.WithoutRedirects().Get("/beta").AssertRedirect("/upgrade")
	client.ActingAs(guestUser).WithoutRedirects().Get("/beta").AssertRedirect("/upgrade")
	client.ActingAs(admin).Get("/beta").AssertOK().AssertSee("beta-ok")

	// RedirectIntendedRoute falls back to named route with params when no intended URL
	client.WithoutRedirects().Post("/sign-in?team=7", nil).AssertRedirect("/teams/7")

	// RedirectIntendedRoute uses stored intended URL when Authenticate intercepted a GET
	browser := client.NewBrowser().WithoutRedirects()
	browser.Get("/secret").AssertRedirect("/login")
	browser.Post("/sign-in", nil).AssertRedirect("/secret")
}

type showPostPage struct {
	Title    string `json:"title"`
	Draft    bool   `json:"draft,omitzero"`
	Comments any    `json:"comments"`
	Ignored  string `json:"-"`
}

func (showPostPage) Component() string { return "Posts/Show" }

func TestErgonomicsInertiaOptionalPropsAndRenderPage(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Views:     testviews.Files,
		ViewFuncs: testviews.Funcs,
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(inertia.Middleware{})
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/dashboard", func(*web.Request) *web.Response {
					return inertia.Render("Dashboard")
				})
				route.Get("/merged", func(*web.Request) *web.Response {
					return inertia.Render("Dashboard", inertia.Props{"a": 1}, inertia.Props{"b": 2})
				})
				route.Get("/posts/1", func(*web.Request) *web.Response {
					return inertia.RenderPage(showPostPage{
						Title:    "Hello",
						Comments: inertia.Optional(func(context.Context) (any, error) { return []string{"nice"}, nil }),
						Ignored:  "secret",
					})
				})
			},
		},
	})

	v := client.WithHeader("X-Inertia", "true")
	v.Get("/dashboard").AssertOK().AssertJSONPath("component", "Dashboard")
	v.Get("/merged").AssertOK().
		AssertProp("a", 1).
		AssertProp("b", 2)

	v.Get("/posts/1").AssertOK().
		AssertJSONPath("component", "Posts/Show").
		AssertProp("title", "Hello").
		AssertPropMissing("draft").
		AssertPropMissing("comments").
		AssertPropMissing("Ignored")

	v.WithHeader("X-Inertia-Partial-Component", "Posts/Show").
		WithHeader("X-Inertia-Partial-Data", "comments").
		Get("/posts/1").AssertOK().
		AssertProp("comments", []string{"nice"})
}
