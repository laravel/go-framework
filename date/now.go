package date

import (
	"context"
	"time"
	// Locations such as America/Chicago load on servers without a zoneinfo
	// database, such as a container built from scratch.
	_ "time/tzdata"

	"go.laravel.com/internal/scope"
)

// Now returns the current time from the application clock carried in ctx. In
// production this matches [time.Now], while tests can freeze or advance it
// using laraveltest.Travel or laraveltest.Freeze.
//
// Laravel reads the clock through Now for sessions, cache expiration, signed
// URLs, rate limits, delayed jobs, and model timestamps. Reading time through
// Now in your own code lets tests control time without sleeping:
//
//	if post.PublishAt.After(date.Now(r)) {
//		return web.Abort(http.StatusNotFound)
//	}
//
// Now panics if ctx does not carry an application scope.
func Now(ctx context.Context) time.Time {
	return scope.ClockOf(ctx, "date.Now").Now()
}

// Today returns the current calendar [Date] in the location of [Now], which is
// typically the server's time zone or UTC. When you need the current date in a
// specific user's time zone, use [TodayIn] instead, because shortly after
// midnight UTC it may still be yesterday in another time zone. Today panics if
// ctx does not carry an application scope.
func Today(ctx context.Context) Date {
	return Of(Now(ctx))
}

// TodayIn returns the current calendar [Date] in loc, such as a user's local
// time zone:
//
//	today := date.TodayIn(r, chicago)
//	if invoice.DueOn.Before(today) {
//		// The invoice is overdue...
//	}
//
// TodayIn panics if ctx does not carry an application scope.
func TodayIn(ctx context.Context, loc *time.Location) Date {
	return Of(Now(ctx).In(loc))
}
