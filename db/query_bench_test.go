package db_test

import (
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

func BenchmarkQueryBuilder(b *testing.B) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(b.Context())
	for _, statement := range []string{
		"create table workspaces (id integer, warehouse_id integer, context text, deleted_at text)",
		"create table docks (id integer, workspace_id integer, name text, code text, kind text, created_at text, updated_at text, deleted_at text)",
		"insert into workspaces (id, warehouse_id, context) values (2, 3, 'receiving')",
		"insert into docks (id, workspace_id, name, code, kind, created_at, updated_at) values (1, 2, 'Receiving', 'R1', 'dock', '2026-11-10', '2026-11-10')",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			b.Fatal(err)
		}
	}

	docks := func(warehouseID int) *db.Query {
		return db.Table("docks").
			Join("workspaces", "workspaces.id", "=", "docks.workspace_id").
			Where("workspaces.warehouse_id", "=", warehouseID).
			WhereNull("docks.deleted_at").
			WhereNull("workspaces.deleted_at").
			Select("docks.id", "docks.workspace_id", "docks.name", "docks.code", "docks.kind", "workspaces.context as board_context").
			SelectRaw("docks.created_at as created_at").
			SelectRaw("docks.updated_at as updated_at").
			Where("workspaces.context", "=", "receiving").
			OrderBy("docks.id")
	}

	b.Run("ToSQL", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := docks(3).ToSQL(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Get", func(b *testing.B) {
		type dock struct {
			ID           int
			WorkspaceID  int
			Name         string
			Code         string
			Kind         string
			BoardContext string
			CreatedAt    string
			UpdatedAt    string
		}

		b.ReportAllocs()
		for b.Loop() {
			rows, err := docks(3).Get[dock](ctx)
			if err != nil || len(rows) != 1 {
				b.Fatalf("Get = %+v, %v", rows, err)
			}
		}
	})
}
