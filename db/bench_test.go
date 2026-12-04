package db_test

import (
	"context"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

var (
	benchSQL  string
	benchExpr db.Expr
)

// BenchmarkWhereIn builds an IN list from a slice, which elements converts
// without reflecting over each value.
func BenchmarkWhereIn(b *testing.B) {
	ctx := db.Unavailable(nil).Context(b.Context())
	ids := make([]int64, 1000)
	for i := range ids {
		ids[i] = int64(i)
	}
	for b.Loop() {
		sql, _, err := db.Table("posts").WhereIn("id", ids).ToSQL(ctx)
		if err != nil {
			b.Fatal(err)
		}
		benchSQL = sql
	}
}

// BenchmarkQuote quotes identifiers, most of which need no rewriting.
func BenchmarkQuote(b *testing.B) {
	for _, c := range []struct{ name, identifier string }{
		{"plain", "users"},
		{"qualified", "users.email"},
		{"alias", "users as u"},
		{"quote in name", `we"ird`},
	} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				benchSQL = db.Postgres.Quote(c.identifier)
			}
		})
	}
}

type benchRow struct {
	ID    int64
	Name  string
	Email string
	Votes int64
}

// BenchmarkScanRows scans a result set into structs, whose plan is built
// once per column list instead of once per row.
func BenchmarkScanRows(b *testing.B) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(context.Background())
	if _, err := conn.Exec(ctx, "create table bench_users (id integer primary key autoincrement, name varchar(255) not null, email varchar(255) not null, votes integer not null)"); err != nil {
		b.Fatal(err)
	}
	rows := make([]db.Values, 100)
	for i := range rows {
		rows[i] = db.Values{"name": "Taylor", "email": "taylor@example.com", "votes": i}
	}
	if err := db.Table("bench_users").Insert(ctx, rows...); err != nil {
		b.Fatal(err)
	}

	var users []benchRow
	for b.Loop() {
		users = users[:0]
		if err := db.Table("bench_users").OrderBy("id").GetInto(ctx, &users); err != nil {
			b.Fatal(err)
		}
		if len(users) != len(rows) {
			b.Fatalf("read %d rows, want %d", len(users), len(rows))
		}
	}
}

// BenchmarkInsert writes several rows at once, which one builder writes
// without a temporary slice and join per row.
func BenchmarkInsert(b *testing.B) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(context.Background())
	if _, err := conn.Exec(ctx, "create table bench_inserts (id integer primary key autoincrement, name varchar(255) not null, email varchar(255) not null, votes integer not null)"); err != nil {
		b.Fatal(err)
	}
	rows := make([]db.Values, 8)
	for i := range rows {
		rows[i] = db.Values{"name": "Taylor", "email": "taylor@example.com", "votes": i}
	}
	for b.Loop() {
		if err := db.Table("bench_inserts").Insert(ctx, rows...); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkIn expands a slice into placeholders for a raw query.
func BenchmarkIn(b *testing.B) {
	ids := make([]int64, 1000)
	for i := range ids {
		ids[i] = int64(i)
	}
	for b.Loop() {
		benchExpr = db.In(ids)
	}
}
