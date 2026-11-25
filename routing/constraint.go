package routing

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"

	"go.laravel.com/web"
)

// A Constraint reports whether a route parameter's value is one the route
// answers. [Route.Where] and [Router.Where] restrict parameters with one:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// A request whose parameter doesn't fit gets a 404, and the route's handler
// never runs. An optional parameter that the request leaves out isn't
// checked.
type Constraint func(value string) bool

var (
	number       = regexp.MustCompile(`^[0-9]+$`)
	alpha        = regexp.MustCompile(`^[a-zA-Z]+$`)
	alphaNumeric = regexp.MustCompile(`^[a-zA-Z0-9]+$`)
	uuid         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	ulid         = regexp.MustCompile(`^[0-7][0-9a-hjkmnp-tv-zA-HJKMNP-TV-Z]{25}$`)
)

// Number accepts digits only, such as 42.
func Number(value string) bool { return number.MatchString(value) }

// Alpha accepts ASCII letters only, such as taylor.
func Alpha(value string) bool { return alpha.MatchString(value) }

// AlphaNumeric accepts ASCII letters and digits only, such as abc123.
func AlphaNumeric(value string) bool { return alphaNumeric.MatchString(value) }

// UUID accepts a UUID in any case, such as
// 9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d.
func UUID(value string) bool { return uuid.MatchString(value) }

// ULID accepts a ULID in any case, such as 01ARZ3NDEKTSV4RRFFQ69G5FAV.
func ULID(value string) bool { return ulid.MatchString(value) }

// In accepts the given values only, compared exactly:
//
//	route.Get("/categories/{category}", categories.Show).
//		Where("category", routing.In("movies", "songs", "paintings"))
func In(values ...string) Constraint {
	values = slices.Clone(values)

	return func(value string) bool { return slices.Contains(values, value) }
}

// Matches accepts values that the regular expression matches as a whole,
// as if it began with ^ and ended with $:
//
//	route.Get("/posts/{slug}", posts.Show).Where("slug", routing.Matches(`[a-z0-9-]+`))
//
// It panics when the expression doesn't compile, as a route that can't
// work should stop the application where it's registered.
func Matches(pattern string) Constraint {
	compiled, err := regexp.Compile(`^(?:` + pattern + `)$`)
	if err != nil {
		panic(fmt.Sprintf("routing.Matches: %v", err))
	}

	return compiled.MatchString
}

// Where returns a router whose routes restrict the parameter name, in their
// path or their domain, to the values that constraint accepts. Routes that
// have no such parameter are unaffected, so a router may restrict every id
// in a file at once:
//
//	route = route.Where("id", routing.Number)
//
// A constraint on a route itself replaces its router's for the same
// parameter.
func (rt *Router) Where(name string, constraint Constraint) *Router {
	scoped := rt.derive()
	scoped.scope.wheres = with(rt.scope.wheres, name, constraint)

	return scoped
}

// Where restricts the route's parameter name to the values that constraint
// accepts, so a request with another value gets a 404 and the handler
// never runs:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// The application doesn't start when the route has no such parameter.
func (route *Route) Where(name string, constraint Constraint) *Route {
	route.wheres = with(route.wheres, name, constraint)
	route.own = append(route.own, name)

	return route
}

// with returns a copy of wheres with name's constraint set, so routers
// derived from one another don't share a map.
func with(wheres map[string]Constraint, name string, constraint Constraint) map[string]Constraint {
	copied := maps.Clone(wheres)
	if copied == nil {
		copied = map[string]Constraint{}
	}
	copied[name] = constraint

	return copied
}

// checkWheres reports a constraint the route set on a parameter that it
// doesn't have.
func (route *Route) checkWheres(params []string) error {
	for _, name := range route.own {
		if !slices.Contains(params, name) {
			return fmt.Errorf("it restricts the parameter %q, but the route has no such parameter", name)
		}
	}

	return nil
}

// constrained returns handler behind the route's constraints, or handler
// itself when it has none. The constraints run before the route's
// middleware, so a value that doesn't fit is a 404 as an unknown path is.
func (route *Route) constrained(handler web.Handler) web.Handler {
	if len(route.wheres) == 0 {
		return handler
	}

	return func(r *web.Request) *web.Response {
		for name, fits := range route.wheres {
			if value := r.PathValue(name); value != "" && !fits(value) {
				return web.Abort(http.StatusNotFound)
			}
		}

		return handler(r)
	}
}
