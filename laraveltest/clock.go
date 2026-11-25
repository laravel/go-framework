package laraveltest

import (
	"time"

	"go.laravel.com/internal/scope"
)

// Travel moves the application's time forward by d, and stops it there, to
// test what happens later, such as a signed URL or a session expiring,
// without waiting:
//
//	client.Travel(25 * time.Hour).Get(link).AssertForbidden()
//
// The time stands still until [Client.TravelBack]. date.Now and Laravel's
// own expirations read it. Each application under test has its own clock,
// so tests that run in parallel don't move each other's time. Travel
// returns c.
func (c *Client) Travel(d time.Duration) *Client {
	return c.TravelTo(c.clock().Now().Add(d))
}

// TravelTo moves the application's time to t, and stops it there, as
// [Client.Travel] does. date.Now returns the time in the local zone, as
// time.Now does, whichever zone t is in. For calendar units, add them to
// date.Now, as in client.TravelTo(date.Now(client.Context()).AddDate(0, 1, 0)).
func (c *Client) TravelTo(t time.Time) *Client {
	c.clock().StopAt(t)

	return c
}

// Now returns the application's time, as date.Now does in the code under
// test, so a test can compute times relative to it:
//
//	later := client.FreezeSecond().Now().Add(2 * time.Hour)
func (c *Client) Now() time.Time {
	return c.clock().Now()
}

// Freeze stops the application's time where it is.
func (c *Client) Freeze() *Client {
	return c.TravelTo(c.clock().Now())
}

// FreezeSecond stops the application's time at the start of the current
// second, so a time the test compares with one a database stored to the
// second matches exactly.
func (c *Client) FreezeSecond() *Client {
	return c.TravelTo(c.clock().Now().Truncate(time.Second))
}

// TravelBack returns the application to the present, so its time is the
// system's time again.
func (c *Client) TravelBack() *Client {
	c.clock().Run()

	return c
}

func (c *Client) clock() *scope.Clock {
	return scope.ClockOf(c.app.Context(c.t.Context()), "laraveltest.Client.Travel")
}
