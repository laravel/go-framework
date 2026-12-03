package cache

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
)

// TestPruningFollowsTheTransaction checks the hourly cleanup against the
// caller's transaction: a rollback must not spend the hour's attempt, and a
// commit must delete expired rows only after the caller's rows are durable.
func TestPruningFollowsTheTransaction(t *testing.T) {
	for _, u := range []struct{ name, url string }{
		{"sqlite", "sqlite:" + t.TempDir() + "/database.sqlite"},
		{"postgres", os.Getenv("LARAVEL_TEST_POSTGRES_URL")},
		{"mysql", os.Getenv("LARAVEL_TEST_MYSQL_URL")},
	} {
		t.Run(u.name, func(t *testing.T) {
			if u.url == "" {
				t.Skip("no database URL is set")
			}
			conn := openCacheTables(t, u.url)
			const values, locks = "cacheprune_cache", "cacheprune_locks"

			t.Run("rollback", func(t *testing.T) {
				store, c := dueStore(t, conn, values, locks)
				ctx := conn.Context(t.Context())
				insertExpired(t, ctx, conn, values, locks)
				attempt := store.pruned.Load()
				rollback := errors.New("rolled back")

				err := db.Transaction(ctx, func(ctx context.Context) error {
					if err := c.Put(ctx, "fresh", "new", time.Hour); err != nil {
						return err
					}
					if keys := cacheKeys(t, ctx, values); !slices.Contains(keys, "app_stale") || !slices.Contains(keys, "app_fresh") {
						t.Errorf("inside the transaction the cache holds %v, want app_stale and app_fresh", keys)
					}
					return rollback
				})
				if !errors.Is(err, rollback) {
					t.Fatal(err)
				}
				if keys := cacheKeys(t, ctx, values); slices.Contains(keys, "app_fresh") || !slices.Contains(keys, "app_stale") {
					t.Errorf("after rollback the cache holds %v, want only app_stale", keys)
				}
				if store.pruned.Load() != attempt {
					t.Error("the rolled back transaction consumed this hour's prune")
				}

				if err := c.Put(ctx, "other", "x", time.Hour); err != nil {
					t.Fatal(err)
				}
				if keys := cacheKeys(t, ctx, values); slices.Contains(keys, "app_stale") || !slices.Contains(keys, "app_other") {
					t.Errorf("the next write left the cache holding %v, want app_other and not app_stale", keys)
				}
			})

			t.Run("commit", func(t *testing.T) {
				store, c := dueStore(t, conn, values, locks)
				ctx := conn.Context(t.Context())
				insertExpired(t, ctx, conn, values, locks)
				attempt := store.pruned.Load()

				err := db.Transaction(ctx, func(ctx context.Context) error {
					if err := c.Put(ctx, "fresh", "new", time.Hour); err != nil {
						return err
					}
					if keys := cacheKeys(t, ctx, values); !slices.Contains(keys, "app_stale") {
						t.Errorf("the transaction deleted expired rows before it committed: %v", keys)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if keys := cacheKeys(t, ctx, values); slices.Contains(keys, "app_stale") || !slices.Contains(keys, "app_fresh") {
					t.Errorf("after commit the cache holds %v, want only app_fresh", keys)
				}
				if left := cacheKeys(t, ctx, locks); len(left) != 0 {
					t.Errorf("after commit the locks table holds %v, want no expired locks", left)
				}
				if store.pruned.Load() == attempt {
					t.Error("a successful prune did not record that it ran")
				}
			})
		})
	}
}

func dueStore(t *testing.T, conn *db.DB, values, locks string) (*DatabaseStore, *Cache) {
	t.Helper()
	store := NewDatabaseStore(conn, values, conn, locks)
	store.pruned.Store(time.Now().Add(-2 * time.Hour).Unix())
	return store, New(store, "app_")
}

func insertExpired(t *testing.T, ctx context.Context, conn *db.DB, values, locks string) {
	t.Helper()
	if _, err := db.Table(values).On(conn).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Table(locks).On(conn).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-time.Minute)
	if err := db.Table(values).On(conn).Insert(ctx, db.Values{"key": "app_stale", "value": "old", "expiration": expired}); err != nil {
		t.Fatal(err)
	}
	if err := db.Table(locks).On(conn).Insert(ctx, db.Values{"key": "app_lock", "owner": "someone", "expiration": expired}); err != nil {
		t.Fatal(err)
	}
}

func cacheKeys(t *testing.T, ctx context.Context, table string) []string {
	t.Helper()
	keys, err := db.Table(table).OrderBy("key").Pluck[string](ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func openCacheTables(t *testing.T, url string) *db.DB {
	t.Helper()
	conn, err := db.Open(db.Config{URL: url}, postgres.Driver, mysql.Driver, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	value, datetime := "text", "datetime"
	switch conn.Dialect() {
	case db.Postgres:
		datetime = "timestamp(6)"
	case db.MySQL, db.MariaDB:
		value, datetime = "mediumtext", "datetime(6)"
	}
	key := conn.Dialect().Quote("key")
	for _, statement := range []string{
		"drop table if exists cacheprune_cache",
		"drop table if exists cacheprune_locks",
		"create table cacheprune_cache (" + key + " varchar(255) primary key, value " + value + " not null, expiration " + datetime + " not null)",
		"create table cacheprune_locks (" + key + " varchar(255) primary key, owner varchar(255) not null, expiration " + datetime + " not null)",
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return conn
}
