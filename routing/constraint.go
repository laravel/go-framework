package routing

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Constraint reports whether a captured route parameter value is valid for a
// route. Attach constraints with [Route.Where] or [Router.Where]:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// When a parameter fails its constraint, the route doesn't match, and the
// request continues as one for an unknown path does. Omitted optional
// parameters are not checked.
type Constraint func(value string) bool

// Number matches non-empty ASCII digit strings, such as "42".
func Number(value string) bool {
	return every(value, isDigit)
}

// Alpha matches non-empty ASCII letter strings, such as "taylor".
func Alpha(value string) bool {
	return every(value, isLetter)
}

// AlphaNumeric matches non-empty ASCII letter and digit strings, such as
// "abc123".
func AlphaNumeric(value string) bool {
	return every(value, func(c byte) bool { return isLetter(c) || isDigit(c) })
}

// UUID matches a canonical UUID in any letter case, such as
// "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d".
func UUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i := range len(value) {
		switch i {
		case 8, 13, 18, 23:
			if value[i] != '-' {
				return false
			}
		default:
			if !isHex(value[i]) {
				return false
			}
		}
	}

	return true
}

// crockford is the alphabet of a ULID, in both letter cases.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZabcdefghjkmnpqrstvwxyz"

// ULID matches a canonical ULID in any letter case, such as
// "01ARZ3NDEKTSV4RRFFQ69G5FAV".
func ULID(value string) bool {
	// The first character holds the top bits of a 48-bit timestamp.
	return len(value) == 26 && '0' <= value[0] && value[0] <= '7' &&
		every(value[1:], func(c byte) bool { return strings.IndexByte(crockford, c) >= 0 })
}

// In returns a [Constraint] that accepts only exact matches from values:
//
//	route.Get("/categories/{category}", categories.Show).
//		Where("category", routing.In("movies", "songs", "paintings"))
func In(values ...string) Constraint {
	values = slices.Clone(values)

	return func(value string) bool { return slices.Contains(values, value) }
}

// Matches returns a [Constraint] that requires the entire parameter value to
// match the regular expression pattern (implicitly anchored with ^ and $):
//
//	route.Get("/posts/{slug}", posts.Show).Where("slug", routing.Matches(`[a-z0-9-]+`))
//
// Matches panics if pattern is not a valid regular expression.
func Matches(pattern string) Constraint {
	compiled, err := regexp.Compile(`^(?:` + pattern + `)$`)
	if err != nil {
		panic(fmt.Sprintf("routing.Matches: %v", err))
	}

	return compiled.MatchString
}

// Where returns a derived [Router] that applies constraint to the path or
// domain parameter named name on every route that declares it. Routes without
// that parameter are unaffected, so you can apply shared constraints across a
// group:
//
//	route = route.Where("id", routing.Number)
//
// A constraint set directly on a [Route] via [Route.Where] overrides the
// router's constraint for the same parameter.
func (rt *Router) Where(name string, constraint Constraint) *Router {
	scoped := rt.derive()
	scoped.scope.wheres = with(rt.scope.wheres, name, constraint)

	return scoped
}

// Where restricts the route's parameter name to values accepted by constraint.
// The route doesn't match requests with other values:
//
//	route.Get("/users/{user}", users.Show).Where("user", routing.Number)
//
// [Router.Handler] returns an error if the route does not declare a parameter
// named name.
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

// wheresOn returns the route's constraints on params. A router's constraints
// may name parameters that the route doesn't have.
func (route *Route) wheresOn(params []string) map[string]Constraint {
	wheres := maps.Clone(route.wheres)
	maps.DeleteFunc(wheres, func(name string, _ Constraint) bool { return !slices.Contains(params, name) })

	return wheres
}

// every reports whether value is non-empty and accepts holds for each of its
// bytes.
func every(value string, accepts func(c byte) bool) bool {
	if value == "" {
		return false
	}
	for i := range len(value) {
		if !accepts(value[i]) {
			return false
		}
	}

	return true
}

func isDigit(c byte) bool  { return '0' <= c && c <= '9' }
func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }
func isHex(c byte) bool    { return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }
