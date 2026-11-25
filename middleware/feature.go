package middleware

import (
	"fmt"
	"net/http"
	"reflect"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/feature"
	"github.com/laravel/go-framework/web"
)

// RequireFeature keeps requests out of the routes it runs on unless
// the feature is active for the scope that scope finds in the request, such
// as the logged-in user:
//
//	route.Middleware(middleware.RequireFeature(features.NewAPI, loggedIn)).
//		Get("/api/servers", servers.Index)
//
//	func loggedIn(r *web.Request) (*models.User, error) {
//		return r.User[models.User](), nil
//	}
//
// A request without the feature gets a 400 Bad Request, unless
// [FeatureRequirement.Otherwise] gives it a handler. A guest, for whom scope
// returns a nil pointer, has the features that run for guests. An
// application-wide feature takes a nil scope.
//
// RequireFeature panics when scope is nil and the feature isn't
// application-wide.
func RequireFeature[S feature.Scope, V any](flag *feature.Flag[S, V], scope func(r *web.Request) (S, error)) FeatureRequirement[S, V] {
	if scope == nil && reflect.TypeFor[S]() != reflect.TypeFor[feature.Global]() {
		panic(fmt.Sprintf("middleware: RequireFeature needs a scope for %s, which is checked for %s: pass a function that finds one in the request", flag.Name(), reflect.TypeFor[S]()))
	}

	return FeatureRequirement[S, V]{flag: flag, scope: scope}
}

// FeatureRequirement is the middleware that [RequireFeature] returns.
type FeatureRequirement[S feature.Scope, V any] struct {
	flag      *feature.Flag[S, V]
	scope     func(r *web.Request) (S, error)
	otherwise web.Handler
}

// Otherwise returns the middleware with a handler that answers in place of
// the route's when the feature isn't active, such as a redirect:
//
//	middleware.RequireFeature(features.NewAPI, loggedIn).Otherwise(func(r *web.Request) *web.Response {
//		return web.Redirect("/upgrade")
//	})
func (m FeatureRequirement[S, V]) Otherwise(handler web.Handler) FeatureRequirement[S, V] {
	m.otherwise = handler

	return m
}

func (m FeatureRequirement[S, V]) Handle(r *web.Request, next web.Next) *web.Response {
	var scope S
	if m.scope != nil {
		var err error
		if scope, err = m.scope(r); err != nil {
			return web.Fail(err)
		}
	}

	active, err := feature.For(scope).Active(r, m.flag)
	switch {
	case err != nil:
		return web.Fail(err)
	case active:
		return next(r)
	case m.otherwise != nil:
		return m.otherwise.Respond(r)
	case config.From(r).App.Debug:
		return web.Abortf(http.StatusBadRequest, "The %s feature isn't active.", m.flag.Name())
	}

	return web.Abort(http.StatusBadRequest)
}
