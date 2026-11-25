package date

import (
	"context"
	"time"
	// Locations such as America/Chicago load on servers without a zoneinfo
	// database, such as a container built from scratch.
	_ "time/tzdata"

	"go.laravel.com/internal/scope"
)

// Now returns the current time on the clock of the application that ctx
// carries. It's time.Now, unless a test has moved the application's time
// with laraveltest's Travel or Freeze. Laravel reads the time this way for
// sessions, cache expiry, signed URLs, rate limits, delayed jobs, and model
// timestamps, so read it the same way in your code, and tests can move it
// instead of waiting:
//
//	if post.PublishAt.After(date.Now(r)) {
//		return web.Abort(http.StatusNotFound)
//	}
//
// It panics when ctx doesn't carry the application.
func Now(ctx context.Context) time.Time {
	return scope.ClockOf(ctx, "date.Now").Now()
}

// Today returns the current date in the location of [Now]'s time, which is
// the server's, usually UTC. For a user's day, use [TodayIn]: just after
// midnight UTC, it's still yesterday in America/Chicago.
func Today(ctx context.Context) Date {
	return Of(Now(ctx))
}

// TodayIn returns the current date in loc, such as a user's time zone:
//
//	today := date.TodayIn(r, chicago)
//	if invoice.DueOn.Before(today) {
//		// The invoice is overdue...
//	}
//
// It panics when ctx doesn't carry the application.
func TodayIn(ctx context.Context, loc *time.Location) Date {
	return Of(Now(ctx).In(loc))
}
