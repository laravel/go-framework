package laravel

import (
	"strings"
	"testing"
	"time"

	"github.com/laravel/go-framework/cache"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/crypt"
	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/db/sqlite"
)

// databaseCacheApplication returns an application on an in-memory SQLite
// database that has the cache's tables.
func databaseCacheApplication(t *testing.T) *App {
	t.Helper()
	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.App.Env = config.Testing
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	cfg.Database.URL = "sqlite::memory:"
	app, err := New(Options{Config: cfg, Drivers: []db.Driver{sqlite.Driver}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	for _, statement := range []string{
		`create table cache ("key" varchar(255) primary key, value text not null, expiration datetime not null)`,
		`create table cache_locks ("key" varchar(255) primary key, owner varchar(255) not null, expiration datetime not null)`,
	} {
		if _, err := app.kernel.DB.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}

	return app
}

func TestCacheClearEmptiesTheStoreItIsGiven(t *testing.T) {
	app := databaseCacheApplication(t)
	ctx := app.Context(t.Context())
	if err := cache.Put(ctx, "greeting", "hello", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := cache.Named(ctx, "database").Put(ctx, "report", "monthly", time.Hour); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runCommand(t, app, "cache:clear", "database")
	if err != nil || stdout != "Cache store `database` cleared.\n" {
		t.Errorf("cache:clear database printed %q (%v), want %q", stdout, err, "Cache store `database` cleared.\n")
	}
	if has, _ := cache.Named(ctx, "database").Has(ctx, "report"); has {
		t.Error("cache:clear database kept the database store's value")
	}
	if has, _ := cache.Has(ctx, "greeting"); !has {
		t.Error("cache:clear database emptied the memory store too")
	}

	if _, _, err := runCommand(t, app, "cache:clear", "nowhere"); err == nil || !strings.Contains(err.Error(), `"nowhere", which isn't a cache store`) {
		t.Errorf("cache:clear nowhere returned %v, want an error that the store doesn't exist", err)
	}
}

func TestCachePruneDeletesExpiredRows(t *testing.T) {
	app := databaseCacheApplication(t)
	ctx := app.Context(t.Context())
	store := cache.Named(ctx, "database")
	if err := store.Put(ctx, "stale", "old", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, "fresh", "new", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := app.kernel.DB.Exec(t.Context(), `update cache set expiration = '2000-01-01 00:00:00' where "key" like '%stale'`); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runCommand(t, app, "cache:prune", "database")
	if err != nil || stdout != "Expired cache values pruned.\n" {
		t.Errorf("cache:prune database printed %q (%v), want %q", stdout, err, "Expired cache values pruned.\n")
	}
	rows, err := db.Table("cache").On(app.kernel.DB).Count(t.Context())
	if err != nil || rows != 1 {
		t.Errorf("the cache table has %d rows (%v), want only the fresh one", rows, err)
	}

	stdout, _, err = runCommand(t, app, "cache:prune")
	if want := "The cache store expires its values itself, so there's nothing to prune.\n"; err != nil || stdout != want {
		t.Errorf("cache:prune on the memory store printed %q (%v), want %q", stdout, err, want)
	}
}
