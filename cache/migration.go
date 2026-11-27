package cache

import (
	"cmp"
	"context"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/schema"
)

// CreateTables creates the cache and cache_locks tables used by the database
// cache store. Register it directly in database/migrations/migrations.go:
//
//	{Name: "0001_01_01_000001_create_cache_table", Run: cache.CreateTables}
//
// Table names follow DB_CACHE_TABLE and DB_CACHE_LOCK_TABLE when configured,
// defaulting to "cache" and "cache_locks".
func CreateTables(ctx context.Context) error {
	valuesTable, locksTable := "cache", "cache_locks"
	if app, ok := scope.Find[interface{ Config() *config.Config }](ctx); ok {
		cfg := app.Config().Cache
		valuesTable = cmp.Or(cfg.Table, valuesTable)
		locksTable = cmp.Or(cfg.LockTable, locksTable)
	}

	err := schema.Create(ctx, valuesTable, func(table *schema.Blueprint) {
		table.String("key").Primary()
		table.MediumText("value")
		table.Timestamp("expiration").Index()
	})
	if err != nil {
		return err
	}

	return schema.Create(ctx, locksTable, func(table *schema.Blueprint) {
		table.String("key").Primary()
		table.String("owner")
		table.Timestamp("expiration").Index()
	})
}
