package db_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"go.laravel.com/db"
)

type benchmarkChirp struct {
	ID        int64      `json:"id"`
	Text      string     `json:"text"`
	AuthorID  int64      `json:"author_id"`
	CreatedAt *time.Time `json:"created_at"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// BenchmarkSelectIntoScansAPageOfTimestampedRows scans a 50-row page into a
// struct slice, the path every model query and paginator takes, on SQLite in
// memory and on the servers that LARAVEL_TEST_POSTGRES_URL and
// LARAVEL_TEST_MYSQL_URL name.
func BenchmarkSelectIntoScansAPageOfTimestampedRows(b *testing.B) {
	urls := []struct{ name, url string }{
		{"sqlite", "sqlite::memory:"},
		{"postgres", os.Getenv("LARAVEL_TEST_POSTGRES_URL")},
		{"mysql", os.Getenv("LARAVEL_TEST_MYSQL_URL")},
	}
	for _, u := range urls {
		b.Run(u.name, func(b *testing.B) {
			if u.url == "" {
				b.Skip("no database URL is set")
			}
			ctx := context.Background()
			conn, err := db.Open(db.Config{URL: u.url}, drivers...)
			if err != nil {
				b.Fatal(err)
			}
			defer conn.Close()

			if _, err := conn.Exec(ctx, "drop table if exists benchmark_chirps"); err != nil {
				b.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "create table benchmark_chirps (id bigint primary key, text varchar(255) not null, author_id bigint not null, created_at timestamp null, updated_at timestamp null)"); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _, _ = conn.Exec(ctx, "drop table benchmark_chirps") })
			for id := 1; id <= 200; id++ {
				if _, err := conn.Exec(ctx, fmt.Sprintf("insert into benchmark_chirps values (%d, 'Chirp %d', %d, '2026-01-01 00:00:00', '2026-01-01 00:00:00')", id, id, (id-1)%10+1)); err != nil {
					b.Fatal(err)
				}
			}

			b.ReportAllocs()
			for b.Loop() {
				var page []benchmarkChirp
				if err := conn.SelectInto(ctx, &page, "select id, text, author_id, created_at, updated_at from benchmark_chirps order by id desc limit 50"); err != nil {
					b.Fatal(err)
				}
				if len(page) != 50 {
					b.Fatalf("scanned %d rows, want 50", len(page))
				}
			}
		})
	}
}
