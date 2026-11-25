package laraveltest_test

import (
	"context"
	"reflect"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/internal/testviews"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func TestRequestOptionsKeepTheApplicationsClient(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/whoami", func(r *web.Request) *web.Response {
			theme, _ := r.Cookie("theme")
			name := "guest"
			if member := auth.User[testviews.Member](r); member != nil {
				name = member.Name
			}

			return web.Text(name + " " + r.IP() + " " + r.Header.Get("X-Team") + " " + r.Referer() + " " + r.BearerToken() + " " + theme.Value)
		}).Middleware(auth.Session[testviews.Member]{})
	}}})
	taylor := &testviews.Member{ID: 1, Name: "Taylor"}

	client.WithIP("203.0.113.7").
		WithHeader("X-Team", "acme").
		From("/teams").
		WithToken("tok_123").
		WithCookie("theme", "dark").
		ActingAs(taylor).
		Get("/whoami").
		AssertOK().
		AssertSee("Taylor 203.0.113.7 acme /teams tok_123 dark")

	type tenantKey struct{}
	tenant := client.WithContext(func(ctx context.Context) context.Context { return context.WithValue(ctx, tenantKey{}, "acme") })
	if got := tenant.ActingAs(taylor).Context().Value(tenantKey{}); got != "acme" {
		t.Errorf("the context of a client from WithContext holds the tenant %v, want acme", got)
	}
}

func TestEveryWayToChangeTheClientKeepsTheApplication(t *testing.T) {
	web, app := reflect.TypeFor[*webtest.Client](), reflect.TypeFor[*laraveltest.Client]()
	for i := range web.NumMethod() {
		method := web.Method(i)
		if method.Type.NumOut() != 1 || method.Type.Out(0) != web {
			continue
		}
		if own, ok := app.MethodByName(method.Name); !ok || own.Type.Out(0) != app {
			t.Errorf("laraveltest.Client.%s returns the embedded *webtest.Client, so a chain such as client.%s(...).ActingAs(&user) loses the application: give laraveltest.Client a %s that returns c.with(c.Client.%s(...))", method.Name, method.Name, method.Name, method.Name)
		}
	}
}
