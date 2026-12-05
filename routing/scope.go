package routing

import (
	"fmt"
	"maps"
	"slices"

	"go.laravel.com/web"
)

// ScopeBindings returns a derived [Router] whose [Router.Resource] calls scope
// the resource's parameter to its parent: the model is found through the
// relationship named like the resource, of the model that the parameter before
// it holds. The parent comes from the group's prefix, as in PHP Laravel's
// scopeBindings():
//
//	route.Prefix("/teams/{team}").ScopeBindings().Resource("rooms", routing.Resource{
//		Show: rooms.Show, // finds the room through the team's "rooms".
//	})
//
// A handler finds a scoped model with [model.FromRouteIn], which returns 404
// for a model of another parent. [model.FromRoute] and [model.FromRouteBy]
// panic for a scoped parameter, so a handler can't load a child of any parent
// by mistake. A resource with no parameter in its prefix has no parent, so it
// isn't scoped. To name another relationship, or to scope a route that isn't a
// resource, use [Router.ScopeBinding].
//
// Routing can't look up models, so a wrong relationship name fails on the
// first request that reaches the handler, not when the application starts.
func (rt *Router) ScopeBindings() *Router {
	scoped := rt.derive()
	scoped.scope.resources = true

	return scoped
}

// ScopeBinding returns a derived [Router] that scopes the route parameter
// named param to its parent through the relationship relation. Routes that
// don't declare param are unaffected, so you can apply it across a group:
//
//	route.Prefix("/teams/{team}").
//		ScopeBinding("room", "chambers").
//		Get("/rooms/{room}", rooms.Show)
//
// The parent is the parameter before param in the route's path. See
// [Router.ScopeBindings]. A scope set on a [Route] via [Route.ScopeBinding]
// overrides the router's scope for the same parameter.
func (rt *Router) ScopeBinding(param, relation string) *Router {
	scoped := rt.derive()
	scoped.scope.scoped = withScope(rt.scope.scoped, param, relation)

	return scoped
}

// ScopeBinding scopes the route's parameter param to its parent through the
// relationship relation, as [Router.ScopeBinding] does:
//
//	route.Get("/teams/{team}/rooms/{room}", rooms.Show).ScopeBinding("room", "rooms")
//
// [Router.Handler] returns an error if the route does not declare a parameter
// named param, or if no parameter comes before it.
func (route *Route) ScopeBinding(param, relation string) *Route {
	route.scoped = withScope(route.scoped, param, relation)
	route.ownScoped = append(route.ownScoped, param)

	return route
}

// withScope returns a copy of scoped with param's relationship set, so
// routers derived from one another don't share a map.
func withScope(scoped map[string]string, param, relation string) map[string]string {
	if relation == "" {
		panic(fmt.Sprintf("routing: ScopeBinding(%q, \"\") needs the name of the parent's relationship", param))
	}

	copied := maps.Clone(scoped)
	if copied == nil {
		copied = map[string]string{}
	}
	copied[param] = relation

	return copied
}

// checkScopes reports a scope that the route's path can't have: one on a
// parameter that the route set but doesn't declare, or on a parameter without
// a parent before it.
func (route *Route) checkScopes(params []string) error {
	for _, name := range route.ownScoped {
		if !slices.Contains(params, name) {
			return fmt.Errorf("it scopes the parameter %q, but the route has no such parameter", name)
		}
	}
	if len(params) > 0 {
		if _, ok := route.scoped[params[0]]; ok {
			return fmt.Errorf("it scopes the parameter %q to its parent, but no parameter comes before it", params[0])
		}
	}

	return nil
}

// scopes returns the scopes of the parameters that the route's path has, or
// nil when it has none. A parameter's parent is the one before it.
func (route *Route) scopes() map[string]web.Scope {
	if len(route.scoped) == 0 {
		return nil
	}

	_, params, err := expand(route.uri)
	if err != nil {
		return nil
	}

	var found map[string]web.Scope
	for i, name := range params {
		relation, ok := route.scoped[name]
		if !ok || i == 0 {
			continue
		}
		if found == nil {
			found = map[string]web.Scope{}
		}
		found[name] = web.Scope{Relationship: relation, Parent: params[i-1]}
	}

	return found
}
