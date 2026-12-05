// Package redistest replaces an application's Redis connections with a [Fake]
// that records the connections your code adds and removes, and returns only the
// clients that your test gives it.
//
// Install a fake on a test client with [New], give it a client for each
// connection the code under test uses, and assert on the connections it added:
//
//	func TestConnectingATeamsRedis(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		redises := redistest.New(client)
//		redises.Use("team:acme", teamRedis)
//
//		client.Post("/teams/acme/redis", url.Values{"url": {"redis://acme.test:6379"}}).AssertOK()
//
//		redises.AssertAdded(func(c redistest.Connection) bool {
//			return c.Name == "team:acme" && c.Server.URL == "redis://acme.test:6379"
//		})
//	}
//
// No code reaches a real Redis server through the registry while the fake is
// installed. A connection that the test did not give a client fails the test.
// The cache, session, and queue stores keep the clients they got when the
// application started.
package redistest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/internal/fake"
	"go.laravel.com/redis"
)

// Connection is a connection that code added to the registry while a [Fake]
// was installed.
type Connection struct {
	// Name is the name that the code gave the connection.
	Name string
	// Server holds the settings that the code gave it.
	Server config.RedisConnection
}

// Fake is a Redis registry that records each connection added or removed and
// returns the clients that [Fake.Use] gave it, instead of opening connections
// to a server. Assertions report failures on the test associated with the
// client passed to [New]. Fake is safe for concurrent use.
type Fake struct {
	t testing.TB

	added   fake.List[Connection]
	removed fake.List[string]

	mu      sync.Mutex
	clients map[string]redis.Client
}

// New installs a [Fake] on the application that client tests and returns it.
// Assertions on the returned fake report failures to the client's test. New
// fails the test if a Redis fake is already installed, and panics if
// client.Context does not carry a test client.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{clients: map[string]redis.Client{}}
	f.t = fake.Install(client, "redistest.New", "keep the fake that call returned, and use it", func(app interface{ Redis() *redis.Connections }) bool {
		return app.Redis().Fake(f)
	})

	return f
}

// Use makes name return c, such as a client of a server that your test
// starts, in place of a connection from the application's configuration or
// one that code adds. A second call for the same name replaces the first.
func (f *Fake) Use(name string, c redis.Client) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.clients[name] = c
}

// Add records a connection that code added. It doesn't open a connection.
func (f *Fake) Add(name string, server config.RedisConnection) {
	f.added.Add(Connection{Name: name, Server: server})
}

// Remove records a connection that code removed.
func (f *Fake) Remove(name string) {
	f.removed.Add(name)
}

// Client returns the client that [Fake.Use] gave name. When the test gave none,
// it fails the test and returns an error, so the code under test stops before
// it reaches a real server.
func (f *Fake) Client(name string) (redis.Client, error) {
	f.mu.Lock()
	c, ok := f.clients[name]
	names := slices.Sorted(maps.Keys(f.clients))
	f.mu.Unlock()
	if ok {
		return c, nil
	}

	message := fmt.Sprintf("redistest: the code used the Redis connection %q, but the test gave the fake no client for it: call Use(%q, client) first. Clients given: %s", name, name, describeNames(names))
	f.t.Errorf("%s", message)

	return nil, errors.New(message)
}

// Added returns a copy of every connection that code added, in order.
func (f *Fake) Added() []Connection {
	return f.added.All()
}

// Removed returns a copy of the name of every connection that code removed, in
// order.
func (f *Fake) Removed() []string {
	return f.removed.All()
}

// AssertAdded fails the test unless code added at least one connection that
// satisfies match.
func (f *Fake) AssertAdded(match func(connection Connection) bool) {
	f.t.Helper()
	for _, connection := range f.Added() {
		if match(connection) {
			return
		}
	}
	f.t.Errorf("redistest: expected a matching connection to be added, but none was. Added: %s", f.describeAdded())
}

// AssertAddedTimes fails the test unless code added exactly count connections.
func (f *Fake) AssertAddedTimes(count int) {
	f.t.Helper()
	if added := len(f.Added()); added != count {
		f.t.Errorf("redistest: expected %d connections to be added, but %d were. Added: %s", count, added, f.describeAdded())
	}
}

// AssertNothingAdded fails the test if code added any connection.
func (f *Fake) AssertNothingAdded() {
	f.t.Helper()
	if len(f.Added()) > 0 {
		f.t.Errorf("redistest: expected no connection to be added, but some were. Added: %s", f.describeAdded())
	}
}

// AssertRemoved fails the test unless code removed the connection called name.
func (f *Fake) AssertRemoved(name string) {
	f.t.Helper()
	if slices.Contains(f.Removed(), name) {
		return
	}
	f.t.Errorf("redistest: expected the connection %q to be removed, but it wasn't. Removed: %s", name, describeNames(f.Removed()))
}

func (f *Fake) describeAdded() string {
	var lines []string
	for _, connection := range f.Added() {
		lines = append(lines, fmt.Sprintf("%s (%s)", connection.Name, connection.Server.URL))
	}

	return describeNames(lines)
}

func describeNames(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}

	return strings.Join(names, ", ")
}
