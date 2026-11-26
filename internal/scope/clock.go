package scope

import (
	"context"
	"sync/atomic"
	"time"
)

// A Clock is an application's clock. It reads the system's time, until a
// test stops it at another, so each application under test keeps its own
// time. The zero Clock reads the system's time. A Clock is safe for
// concurrent use.
type Clock struct {
	stopped atomic.Pointer[time.Time]
}

// Now returns the time the clock shows: the time it stopped at, or else
// time.Now.
func (c *Clock) Now() time.Time {
	if at := c.stopped.Load(); at != nil {
		return *at
	}

	return time.Now()
}

// StopAt stops the clock at t, until Run. The clock shows t in the local
// zone, as time.Now does, so a day computed from it starts at the same
// midnight whether or not the clock is stopped.
func (c *Clock) StopAt(t time.Time) {
	t = t.Round(0).In(time.Local)
	c.stopped.Store(&t)
}

// Run starts the clock again at the system's time.
func (c *Clock) Run() {
	c.stopped.Store(nil)
}

// clocked is what Now reads from the application.
type clocked interface {
	Clock() *Clock
}

// ClockOf returns the clock of the application that ctx carries. It panics
// when ctx carries none, naming function, as [Get] does.
func ClockOf(ctx context.Context, function string) *Clock {
	return Get[clocked](ctx, function).Clock()
}

// Now returns the time on the clock of the application that ctx carries,
// or time.Now when ctx carries none, for framework code that works without
// an application too.
func Now(ctx context.Context) time.Time {
	if app, ok := Find[clocked](ctx); ok {
		return app.Clock().Now()
	}

	return time.Now()
}

// Stopped reports whether a test stopped the clock of the application that
// ctx carries. Time on a stopped clock moves only when the test moves it.
func Stopped(ctx context.Context) bool {
	app, ok := Find[clocked](ctx)

	return ok && app.Clock().stopped.Load() != nil
}
