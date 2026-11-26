package middleware

import (
	"fmt"
	"net/http"
	"reflect"

	"go.laravel.com/config"
	"go.laravel.com/feature"
	"go.laravel.com/web"
)

// RequireFeature returns a [FeatureRequirement] middleware that allows a
// request through only when flag is active for the scope returned by scope,
// such as the signed-in user:
//
//	route.Middleware(middleware.RequireFeature(features.NewAPI, loggedIn)).
//		Get("/api/servers", servers.Index)
//
//	func loggedIn(r *web.Request) (*models.User, error) {
//		return r.User[models.User](), nil
//	}
//
// When the feature is inactive, the middleware responds with 400 Bad Request
// unless you provide a fallback handler via [FeatureRequirement.Otherwise].
// Returning a nil pointer from scope evaluates guest feature rules. Pass nil
// for scope when flag is a global ([feature.Global]) feature.
//
// RequireFeature panics if scope is nil for a non-global feature.
func RequireFeature[S feature.Scope, V any](flag *feature.Flag[S, V], scope func(r *web.Request) (S, error)) FeatureRequirement[S, V] {
	if scope == nil && reflect.TypeFor[S]() != reflect.TypeFor[feature.Global]() {
		panic(fmt.Sprintf("middleware: RequireFeature needs a scope for %s, which is checked for %s: pass a function that finds one in the request", flag.Name(), reflect.TypeFor[S]()))
	}

	return FeatureRequirement[S, V]{flag: flag, scope: scope}
}

// FeatureRequirement is the middleware returned by [RequireFeature].
type FeatureRequirement[S feature.Scope, V any] struct {
	flag      *feature.Flag[S, V]
	scope     func(r *web.Request) (S, error)
	otherwise web.Handler
}

// Otherwise returns a copy of m that runs handler instead of returning 400 Bad
// Request when the feature is inactive:
//
//	middleware.RequireFeature(features.NewAPI, loggedIn).Otherwise(func(r *web.Request) *web.Response {
//		return web.Redirect("/upgrade")
//	})
func (m FeatureRequirement[S, V]) Otherwise(handler web.Handler) FeatureRequirement[S, V] {
	m.otherwise = handler

	return m
}

// Handle evaluates the feature flag for the request's scope and forwards the
// request to next when active, or invokes the fallback handler or aborts with
// 400 Bad Request when inactive.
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
