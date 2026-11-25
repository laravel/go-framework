package routing

import (
	"cmp"
	"fmt"
	"time"

	"go.laravel.com/web"
)

// defaultTimeout is how long a route may take to answer unless it or its
// router says otherwise.
const defaultTimeout = 30 * time.Second

// noTimeout marks a route that may take as long as it likes. Zero is taken:
// it means the route inherits its router's timeout.
const noTimeout time.Duration = -1

// Limits returns a router whose routes accept bodies up to the given
// limits. A field left zero keeps the limit the router already has, and a
// field below zero removes the limit:
//
//	uploads := route.Limits(web.Limits{Uploads: 512 << 20})
//	uploads.Post("/videos", videos.Store)
func (rt *Router) Limits(limits web.Limits) *Router {
	scoped := rt.derive()
	scoped.scope.limits = override(rt.scope.limits, limits)

	return scoped
}

// Timeout returns a router whose routes answer with a 503 when they take
// longer than timeout. Zero or less lets them take as long as they like.
func (rt *Router) Timeout(timeout time.Duration) *Router {
	scoped := rt.derive()
	scoped.scope.timeout = atLeast(timeout)

	return scoped
}

// Limits changes the limits on the bodies the route accepts. A field left
// zero keeps its router's limit, and a field below zero removes the limit.
func (route *Route) Limits(limits web.Limits) *Route {
	route.limits = override(route.limits, limits)

	return route
}

// Timeout makes the route answer with a 503 when it takes longer than
// timeout, whatever its router's timeout is. Zero or less lets it take as
// long as it likes, which suits a long download or an event stream's setup.
//
// The request's context is canceled at the deadline. A handler that is still
// running keeps running until it notices, so pass r to the work it waits
// on.
func (route *Route) Timeout(timeout time.Duration) *Route {
	route.timeout = atLeast(timeout)

	return route
}

func atLeast(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return noTimeout
	}

	return timeout
}

// override returns base with the fields that limits sets.
func override(base, limits web.Limits) web.Limits {
	return web.Limits{
		Body:    cmp.Or(limits.Body, base.Body),
		Uploads: cmp.Or(limits.Uploads, base.Uploads),
		Fields:  cmp.Or(limits.Fields, base.Fields),
		Files:   cmp.Or(limits.Files, base.Files),
	}
}

// within returns handler, answering with a 503 when it takes longer than
// the route's timeout or is still running at the server's shutdown deadline.
func (route *Route) within(handler web.Handler) web.Handler {
	timeout := cmp.Or(route.timeout, defaultTimeout)
	if timeout == noTimeout {
		return handler
	}

	return handler.Within(timeout, fmt.Errorf("routing: %s took longer than %s to answer", route, timeout))
}
