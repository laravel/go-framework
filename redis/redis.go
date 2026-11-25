// Package redis holds an application's Redis connections, and the Redis
// stores of the cache and sessions, through [github.com/redis/go-redis/v9].
//
// [Default] returns the client of the application's default connection,
// and [Connection] the client of another one, from the context of a
// request, job, command, or test:
//
//	views, err := redis.Default(r).Incr(r, "post:42:views").Result()
//
// The client runs every Redis command, pipeline, Lua script, and
// subscription.
package redis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"

	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
)

// Client is a go-redis client, which runs every Redis command, so code that
// keeps one needn't import go-redis as well. It is a *goredis.Client for a
// server, or a *goredis.ClusterClient for a Redis Cluster.
type Client = goredis.UniversalClient

// Nil is the error of a command whose key has no value, such as a GET of a
// missing key. Check for it with errors.Is.
const Nil = goredis.Nil

// Connections are an application's Redis connections: a client for each
// connection in config.Redis.Connections, made the first time it's asked
// for. A client connects on its first command, so an application that
// runs none opens no connection. Its methods are safe for concurrent use.
type Connections struct {
	mu       sync.Mutex
	servers  map[string]config.RedisConnection
	clients  map[string]Client
	replaced []Client
}

// New returns the connections to the servers in cfg.
func New(cfg config.Redis) *Connections {
	servers := maps.Clone(cfg.Connections)
	if servers == nil {
		servers = map[string]config.RedisConnection{}
	}

	return &Connections{servers: servers, clients: map[string]Client{}}
}

// Client returns the client of the connection named name. Every call for a
// name returns the same client, which keeps a pool of connections that its
// callers share. It fails when there's no connection named name, or when
// the connection's settings are invalid.
func (c *Connections) Client(name string) (Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if client, ok := c.clients[name]; ok {
		return client, nil
	}
	server, ok := c.servers[name]
	if !ok {
		return nil, fmt.Errorf("redis: there is no connection named %q in config.Redis.Connections, which has %s", name, strings.Join(slices.Sorted(maps.Keys(c.servers)), ", "))
	}
	client, err := newClient(server)
	if err != nil {
		return nil, fmt.Errorf("redis: the connection %s: %w", name, err)
	}
	c.clients[name] = client

	return client, nil
}

// Add adds a connection named name, or replaces the one of that name, such
// as a connection whose URL the application loads from its database:
//
//	redis.From(ctx).Add("reports", config.RedisConnection{URL: url})
//
// Later calls for name return a client for the new server. A client that
// was returned before keeps its server until the application closes, and
// so do the stores that Laravel made with it when the application
// started, such as the cache's and the sessions'. Adding the settings that
// name already has keeps its client, so code that adds the connection it
// needs on each request opens one pool, not one for each request.
func (c *Connections) Add(name string, server config.RedisConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if current, ok := c.servers[name]; ok && sameServer(current, server) {
		return
	}
	if client, ok := c.clients[name]; ok {
		c.replaced = append(c.replaced, client)
		delete(c.clients, name)
	}
	c.servers[name] = server
}

// Remove removes the connection named name, such as a team's connection
// once the team is deleted, and closes its client. A command still running
// on the client fails, so remove a connection once nothing uses it.
func (c *Connections) Remove(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.servers, name)
	client, ok := c.clients[name]
	if !ok {
		return nil
	}
	delete(c.clients, name)

	return client.Close()
}

func sameServer(a, b config.RedisConnection) bool {
	return a.URL == b.URL && a.DB == b.DB && slices.Equal(a.Cluster, b.Cluster)
}

// application is what package redis reads from the application that a
// context carries.
type application interface {
	Redis() *Connections
}

// From returns the Redis connections of the application that ctx carries,
// such as to add one with [Connections.Add].
func From(ctx context.Context) *Connections {
	return scope.Get[application](ctx, "redis.From").Redis()
}

// Default returns the client of the application's default connection, as
// Connection(ctx, "default") does:
//
//	views, err := redis.Default(r).Incr(r, "post:42:views").Result()
func Default(ctx context.Context) Client {
	return client(ctx, "redis.Default", "default")
}

// Connection returns the client of the application's Redis connection
// named name, one of the connections in config.Redis.Connections, such as
// a reports connection of your own:
//
//	err := redis.Connection(r, "reports").HSet(r, "report:42", "status", "done").Err()
//
// Every call for a name returns the same client, which connects on its
// first command. It panics when there's no connection named name, or when
// the connection's settings are invalid.
func Connection(ctx context.Context, name string) Client {
	return client(ctx, "redis.Connection", name)
}

func client(ctx context.Context, function, name string) Client {
	client, err := scope.Get[application](ctx, function).Redis().Client(name)
	if err != nil {
		panic(err)
	}

	return client
}

// Close closes the clients, and their connections, including those that
// [Connections.Add] replaced. A later Client makes a new one.
func (c *Connections) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var errs []error
	for _, client := range slices.Concat(slices.Collect(maps.Values(c.clients)), c.replaced) {
		errs = append(errs, client.Close())
	}
	clear(c.clients)
	c.replaced = nil

	return errors.Join(errs...)
}

// newClient returns a client for the server, or for the cluster that it
// lists. A context that ends stops a command, so a worker told to stop
// stops waiting for a job, and a request whose client left stops waiting
// for Redis.
func newClient(server config.RedisConnection) (Client, error) {
	if len(server.Cluster) == 0 {
		options, err := clientOptions(server)
		if err != nil {
			return nil, err
		}

		return goredis.NewClient(options), nil
	}

	switch {
	case server.URL != "":
		return nil, errors.New("it sets both URL and Cluster: set one")
	case server.DB != 0:
		return nil, fmt.Errorf("it's a cluster with DB %d, but a cluster has only database 0", server.DB)
	}
	options, err := goredis.ParseClusterURL(server.Cluster[0])
	if err != nil {
		return nil, err
	}
	for _, node := range server.Cluster[1:] {
		other, err := goredis.ParseClusterURL(node)
		if err != nil {
			return nil, err
		}
		options.Addrs = append(options.Addrs, other.Addrs...)
	}
	options.ContextTimeoutEnabled = true

	return goredis.NewClusterClient(options), nil
}

// clientOptions reads the server's URL, with its DB unless the URL names a
// database.
func clientOptions(server config.RedisConnection) (*goredis.Options, error) {
	options, err := goredis.ParseURL(server.URL)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(server.URL)
	if !u.Query().Has("db") && (u.Scheme == "unix" || strings.Trim(u.Path, "/") == "") {
		options.DB = server.DB
	}
	options.ContextTimeoutEnabled = true

	return options, nil
}
