package db_test

import (
	"context"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

// openRewrapBench opens a SQLite database with a few rows for the
// database/sql methods of *db.DB, which read their rows back through
// database/sql as *sql.Rows or *sql.Row.
func openRewrapBench(b *testing.B) *db.DB {
	b.Helper()
	conn, err := db.Open(db.Config{URL: "sqlite:database.sqlite", BasePath: b.TempDir()}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "create table docks (id integer primary key, name text not null)"); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"A", "B", "C", "D", "E"} {
		if _, err := conn.ExecContext(ctx, "insert into docks (name) values (?)", name); err != nil {
			b.Fatal(err)
		}
	}

	return conn
}

func BenchmarkQueryContext(b *testing.B) {
	conn := openRewrapBench(b)
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rows, err := conn.QueryContext(ctx, "select id, name from docks where id > ?", 0)
			if err != nil {
				b.Fatal(err)
			}
			for rows.Next() {
				var id int64
				var name string
				if err := rows.Scan(&id, &name); err != nil {
					b.Fatal(err)
				}
			}
			if err := rows.Close(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkQueryRowContext(b *testing.B) {
	conn := openRewrapBench(b)
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			var name string
			if err := conn.QueryRowContext(ctx, "select name from docks where id = ?", 1).Scan(&name); err != nil {
				b.Fatal(err)
			}
		}
	})
}
