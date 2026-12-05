package redis

import "go.laravel.com/config"

// Fake replaces the clients of a [Connections] registry, so a test can see
// the connections that code adds and removes, and choose the client that each
// name returns. The redistest package implements it. Install one with
// [Connections.Fake].
//
// While a fake is installed, [Connections.Client] returns what the fake's
// Client returns, and [Connections.Add] and [Connections.Remove] call the fake
// and leave the registry's own connections as they are. Stores that already
// hold a client, such as the cache and the sessions, keep it.
type Fake interface {
	// Add is called in place of [Connections.Add].
	Add(name string, server config.RedisConnection)
	// Remove is called in place of [Connections.Remove].
	Remove(name string)
	// Client is called in place of [Connections.Client].
	Client(name string) (Client, error)
}

// Fake replaces the registry's connections with f for later calls to
// [Connections.Client], [Connections.Add], and [Connections.Remove]. It
// returns false, and changes nothing, when the registry has a fake already.
func (c *Connections) Fake(f Fake) bool {
	return c.fake.Set(f)
}
