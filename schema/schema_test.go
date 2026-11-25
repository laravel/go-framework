package schema_test

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/schema"
)

// TestEveryBuilderMethodHasAFunction keeps a migration from needing
// db.From(ctx).Schema().Method(ctx, ...): each of the builder's methods that takes
// a context has a function here.
func TestEveryBuilderMethodHasAFunction(t *testing.T) {
	functions := map[string]any{
		"Create": schema.Create, "Alter": schema.Alter, "Rename": schema.Rename,
		"Drop": schema.Drop, "DropIfExists": schema.DropIfExists, "DropAllTables": schema.DropAllTables,
		"HasTable": schema.HasTable, "HasColumn": schema.HasColumn, "HasColumns": schema.HasColumns, "HasView": schema.HasView, "HasIndex": schema.HasIndex, "HasUnique": schema.HasUnique,
		"Tables": schema.Tables, "Views": schema.Views, "Types": schema.Types,
		"Columns": schema.Columns, "Indexes": schema.Indexes, "ForeignKeys": schema.ForeignKeys,
		"EnsureVectorExtension": schema.EnsureVectorExtension, "WithoutForeignKeyConstraints": schema.WithoutForeignKeyConstraints,
	}

	builder := reflect.TypeFor[*db.SchemaBuilder]()
	for method := range builder.Methods() {
		if method.Type.NumIn() < 2 || method.Type.In(1) != reflect.TypeFor[context.Context]() {
			continue
		}
		function, ok := functions[method.Name]
		if !ok {
			t.Errorf("db.SchemaBuilder.%s takes a context, but package schema has no %[1]s", method.Name)
			continue
		}
		// The function takes what the method takes, without the receiver.
		want := slices.Collect(method.Type.Ins())[1:]
		if got := slices.Collect(reflect.TypeOf(function).Ins()); !slices.Equal(got, want) {
			t.Errorf("schema.%s takes %v, want %v as db.SchemaBuilder.%[1]s does", method.Name, got, want)
		}
	}
}

func TestFunctionsChangeTheTablesOfTheContextsConnection(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx := conn.Context(t.Context())

	err = schema.Create(ctx, "flights", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Alter(ctx, "flights", func(table *schema.Blueprint) { table.String("airline").Nullable() }); err != nil {
		t.Fatal(err)
	}
	if has, err := schema.HasColumn(ctx, "flights", "airline"); !has || err != nil {
		t.Errorf("flights has an airline column: %v (%v), want true", has, err)
	}
	if err := schema.Rename(ctx, "flights", "trips"); err != nil {
		t.Fatal(err)
	}
	if has, err := schema.HasTable(ctx, "trips"); !has || err != nil {
		t.Errorf("trips exists: %v (%v), want true", has, err)
	}
	if err := schema.DropIfExists(ctx, "trips"); err != nil {
		t.Fatal(err)
	}
	if has, err := schema.HasTable(ctx, "trips"); has || err != nil {
		t.Errorf("trips exists after the drop: %v (%v), want false", has, err)
	}
}
