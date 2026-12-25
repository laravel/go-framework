package authguard

import (
	"errors"
	"fmt"
	"slices"

	"go.laravel.com/urls"
)

// pages are the named routes that package auth's emails link to, with the
// parameters each link fills.
var pages = []struct {
	name, links, example string
	params               []string
}{
	{"password.reset", "password reset links", "/reset-password/{token}", []string{"token"}},
	{"verification.verify", "verification links", "/verify-email/{id}/{hash}", []string{"id", "hash"}},
}

// CheckPages returns an error for each page route that lacks a parameter
// its links fill, which would otherwise land in the query string where the
// page never reads it. lookup finds a route by name, as the router's does.
func CheckPages(lookup func(name string) (urls.NamedRoute, bool)) error {
	var problems []error
	for _, page := range pages {
		route, ok := lookup(page.name)
		if !ok {
			continue
		}

		params := route.Params()
		for _, param := range page.params {
			if !slices.Contains(params, param) {
				problems = append(problems, fmt.Errorf("auth: the route named %s is %s, so %s can't fill its {%s} parameter: give it a path such as %s", page.name, route.URI, page.links, param, page.example))
			}
		}
	}

	return errors.Join(problems...)
}
