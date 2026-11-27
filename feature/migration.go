package feature

import (
	"cmp"
	"context"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/schema"
)

// CreateTable creates the features table used by the database feature store.
// Register it directly in database/migrations/migrations.go:
//
//	{Name: "2026_01_01_000000_create_features_table", Run: feature.CreateTable}
//
// The table name follows DB_FEATURE_TABLE when configured, defaulting to
// "features".
func CreateTable(ctx context.Context) error {
	tableName := "features"
	if app, ok := scope.Find[interface{ Config() *config.Config }](ctx); ok {
		tableName = cmp.Or(app.Config().Features.Table, tableName)
	}

	return schema.Create(ctx, tableName, func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.String("scope")
		table.Text("value")
		table.Timestamps()
		table.Unique("name", "scope")
	})
}
