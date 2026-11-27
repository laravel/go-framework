package middleware

import (
	"fmt"
	"net/http"
	"reflect"

	"go.laravel.com/config"
	"go.laravel.com/feature"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/web"
)

// RequireFeature returns a [FeatureRequirement] middleware that allows a
// request through only when flag is active:
//
//	route.Middleware(middleware.RequireFeature(features.NewAPI)).
//		Get("/api/servers", servers.Index)
//
// For a [feature.Global] flag, no scope function is needed. For a user-scoped
// flag (such as *models.User), RequireFeature reads the signed-in user from
// the request's auth middleware automatically (passing a nil pointer for
// guests so guest feature rules apply). For any other scope (such as a team),
// chain [FeatureRequirement.For] to load the scope from the request:
//
//	route.Middleware(middleware.RequireFeature(features.BillingV2).For(loadTeam)).
//		Get("/billing", billing.Index)
//
// When the feature is inactive, the middleware responds with 400 Bad Request
// unless you provide a fallback handler via [FeatureRequirement.Otherwise].
func RequireFeature[S feature.Scope, V any](flag *feature.Flag[S, V]) FeatureRequirement[S, V] {
	return FeatureRequirement[S, V]{flag: flag}
}

// FeatureRequirement is the middleware returned by [RequireFeature].
type FeatureRequirement[S feature.Scope, V any] struct {
	flag      *feature.Flag[S, V]
	scope     func(r *web.Request) (S, error)
	otherwise web.Handler
}

// For returns a copy of m that resolves flag's scope from each request using
// scope instead of the default signed-in user or global scope.
func (m FeatureRequirement[S, V]) For(scope func(r *web.Request) (S, error)) FeatureRequirement[S, V] {
	m.scope = scope

	return m
}

// Otherwise returns a copy of m that runs handler instead of returning 400 Bad
// Request when the feature is inactive:
//
//	middleware.RequireFeature(features.NewAPI).Otherwise(func(r *web.Request) *web.Response {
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
	scope, err := m.resolveScope(r)
	if err != nil {
		return web.Fail(err)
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

func (m FeatureRequirement[S, V]) resolveScope(r *web.Request) (S, error) {
	var zero S
	if m.scope != nil {
		return m.scope(r)
	}
	if reflect.TypeFor[S]() == reflect.TypeFor[feature.Global]() {
		return zero, nil
	}
	g := authguard.Find(r.Context())
	if g == nil {
		panic(fmt.Sprintf("middleware: RequireFeature(%s) needs a scope of type %s: chain .For(func(r *web.Request) (%[2]s, error) { ... }) or attach authentication middleware for %[2]s", m.flag.Name(), reflect.TypeFor[S]()))
	}
	logged := g.User()
	if user, ok := logged.(S); ok {
		return user, nil
	}

	panic(fmt.Sprintf("middleware: RequireFeature(%s) checks %s, but %s %s authenticates %s: chain .For(...) to load %[2]s", m.flag.Name(), reflect.TypeFor[S](), r.Method, r.URL.Path, reflect.TypeOf(logged)))
}
