package laraveltest

import (
	"time"

	"go.laravel.com/internal/scope"
)

// Travel advances the test application's clock by d, freezes it there, and
// returns c for chaining. Use it to test expirations such as signed URLs or
// sessions without sleeping:
//
//	client.Travel(25 * time.Hour).Get(link).AssertForbidden()
//
// The clock stays frozen until [Client.TravelBack] is called. date.Now and
// framework expiration checks read this clock. Each test application has its
// own clock, so parallel tests never affect each other's time.
func (c *Client) Travel(d time.Duration) *Client {
	return c.TravelTo(c.clock().Now().Add(d))
}

// TravelTo sets the test application's clock to t, freezes it there, and
// returns c for chaining. Regardless of t's location, date.Now returns the
// time in the local time zone, matching [time.Now]. For calendar arithmetic,
// pass a computed time such as
// client.TravelTo(date.Now(client.Context()).AddDate(0, 1, 0)).
func (c *Client) TravelTo(t time.Time) *Client {
	c.clock().StopAt(t)

	return c
}

// Now returns the test application's current time, matching what date.Now
// returns inside the code under test:
//
//	later := client.FreezeSecond().Now().Add(2 * time.Hour)
func (c *Client) Now() time.Time {
	return c.clock().Now()
}

// Freeze stops the test application's clock at its current time and returns c
// for chaining.
func (c *Client) Freeze() *Client {
	return c.TravelTo(c.clock().Now())
}

// FreezeSecond stops the test application's clock truncated to the start of
// the current second and returns c for chaining. Use it when comparing
// timestamps with database columns that store whole-second precision.
func (c *Client) FreezeSecond() *Client {
	return c.TravelTo(c.clock().Now().Truncate(time.Second))
}

// TravelBack resumes normal system time for the test application and returns c
// for chaining.
func (c *Client) TravelBack() *Client {
	c.clock().Run()

	return c
}

func (c *Client) clock() *scope.Clock {
	return scope.ClockOf(c.app.Context(c.t.Context()), "laraveltest.Client.Travel")
}
