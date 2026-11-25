package middleware

import (
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/rate"
	"go.laravel.com/web"
)

// Throttle limits how many requests each client may make to the routes it
// runs on, counted in the application's cache:
//
//	route.Middleware(middleware.Throttle{Limit: rate.PerMinute(60)}).
//		Post("/messages", messages.Store)
//
// It counts each logged-in user's requests together, from any device or IP
// address, and each guest by IP address, as the trusted proxies report it.
// The user comes from auth.Session or a request guard's auth.Via, so put the
// throttle after auth.Via on a route that has one. A
// request over the limit doesn't reach the handler: it gets a 429 with a
// Retry-After header. Every response says how many requests are left, in
// X-RateLimit-Limit and X-RateLimit-Remaining.
//
// Routes with the same limits share each client's count, unless their
// throttles have different buckets.
type Throttle struct {
	// Limit is how many requests a client may make. The zero Limit is 60
	// a minute.
	Limit rate.Limit
	// And are more limits that a request must also be within, such as
	// rate.PerDay(1000) on top of a per-minute Limit. A request over one of
	// them counts against none.
	And []rate.Limit
	// Bucket gives the routes a count of their own, apart from other
	// routes with the same limits. A bucket alone names its count, so the
	// count carries over when its limits change, such as when they come
	// from a team's plan.
	Bucket string
	// By counts requests by this key in place of the user or IP address,
	// such as "team:42" for every member of a team.
	By string
	// Global counts every client's requests together, rather than each
	// client's on its own, and takes the place of By. Give a global
	// throttle a Bucket too, so it doesn't share its count with another
	// route's.
	Global bool
}

func (m Throttle) Handle(r *web.Request, next web.Next) *web.Response {
	limit := m.Limit
	if limit == (rate.Limit{}) {
		limit = rate.PerMinute(60)
	}

	quota, err := rate.Attempt(r, m.key(r, limit), limit, m.And...)
	if err != nil {
		return web.Fail(err)
	}

	res := next(r)

	// An inner throttle, or the handler's own rate limit, may have left
	// fewer requests than this one, and the client should see the fewest.
	if reported, err := strconv.Atoi(res.Header.Get("X-RateLimit-Remaining")); err == nil && reported <= quota.Remaining {
		return res
	}
	res.Header.Set("X-RateLimit-Limit", strconv.Itoa(quota.Limit))
	res.Header.Set("X-RateLimit-Remaining", strconv.Itoa(quota.Remaining))

	return res
}

// key names whose requests count together.
func (m Throttle) key(r *web.Request, limit rate.Limit) string {
	var key strings.Builder
	key.WriteString("throttle")
	if m.Bucket != "" {
		key.WriteString("|bucket:" + strconv.Quote(m.Bucket))
	} else {
		key.WriteString(":" + limit.String())
		for _, more := range m.And {
			key.WriteString(":" + more.String())
		}
	}
	user := auth.ID(r)
	switch {
	case m.Global:
		key.WriteString("|global")
	case m.By != "":
		key.WriteString("|by:" + strconv.Quote(m.By))
	case user != "":
		key.WriteString("|user:" + user)
	default:
		key.WriteString("|ip:" + r.IP())
	}

	return key.String()
}
