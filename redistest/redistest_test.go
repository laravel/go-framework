package redistest_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	goredis "github.com/redis/go-redis/v9"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/redis"
	"go.laravel.com/redistest"
)

// recorder is a testing.TB that keeps the failures reported to it, to test
// assertions that should fail.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestAddedAndRemovedConnectionsAreRecordedNotOpened(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	redises := redistest.New(client)
	team := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1"})
	redises.Use("team:acme", team)

	manager := redis.Manager(client.Context())
	manager.Add("team:acme", config.RedisConnection{URL: "redis://acme.test:6379"})
	manager.Add("team:globex", config.RedisConnection{URL: "redis://globex.test:6379", DB: 2})
	if err := manager.Remove("team:globex"); err != nil {
		t.Fatal(err)
	}

	want := []redistest.Connection{
		{Name: "team:acme", Server: config.RedisConnection{URL: "redis://acme.test:6379"}},
		{Name: "team:globex", Server: config.RedisConnection{URL: "redis://globex.test:6379", DB: 2}},
	}
	if diff := cmp.Diff(want, redises.Added()); diff != "" {
		t.Errorf("added (-want +got):\n%s", diff)
	}
	redises.AssertAdded(func(c redistest.Connection) bool {
		return c.Name == "team:acme" && c.Server.URL == "redis://acme.test:6379"
	})
	redises.AssertAddedTimes(2)
	redises.AssertRemoved("team:globex")

	if got := redis.Connection(client.Context(), "team:acme"); got != redis.Client(team) {
		t.Error("the connection did not return the client that Use gave it")
	}
}

func TestAConnectionWithoutAClientFailsTheTestInsteadOfDialing(t *testing.T) {
	failing := &recorder{TB: t}
	cfg := laraveltest.Config()
	cfg.Redis.Connections = map[string]config.RedisConnection{"default": {URL: "redis://127.0.0.1:1"}}
	client := laraveltest.New(failing, laravel.Options{Config: cfg})
	redises := redistest.New(client)
	redises.Use("reports", goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1"}))

	_, err := redis.Manager(client.Context()).Client("default")
	if err == nil || !strings.Contains(err.Error(), `the Redis connection "default"`) {
		t.Fatalf("Client error = %v, want it to name the connection", err)
	}

	want := []string{
		`redistest: the code used the Redis connection "default", but the test gave the fake no client for it: call Use("default", client) first. Clients given: reports`,
	}
	if diff := cmp.Diff(want, failing.failures); diff != "" {
		t.Errorf("failures (-want +got):\n%s", diff)
	}
}

func TestFailedAssertionsNameTheConnections(t *testing.T) {
	failing := &recorder{TB: t}
	client := laraveltest.New(failing, laravel.Options{})
	redises := redistest.New(client)
	redis.Manager(client.Context()).Add("team:acme", config.RedisConnection{URL: "redis://acme.test:6379"})

	redises.AssertAdded(func(c redistest.Connection) bool { return c.Name == "team:globex" })
	redises.AssertAddedTimes(3)
	redises.AssertNothingAdded()
	redises.AssertRemoved("team:acme")

	want := []string{
		"redistest: expected a matching connection to be added, but none was. Added: team:acme (redis://acme.test:6379)",
		"redistest: expected 3 connections to be added, but 1 were. Added: team:acme (redis://acme.test:6379)",
		"redistest: expected no connection to be added, but some were. Added: team:acme (redis://acme.test:6379)",
		`redistest: expected the connection "team:acme" to be removed, but it wasn't. Removed: (none)`,
	}
	if diff := cmp.Diff(want, failing.failures); diff != "" {
		t.Errorf("failures (-want +got):\n%s", diff)
	}
}

func TestAnApplicationHoldsOneRedisFake(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	redistest.New(client)

	if redis.Manager(client.Context()).Fake(&redistest.Fake{}) {
		t.Error("a second fake was installed, want the first to stay")
	}
}
