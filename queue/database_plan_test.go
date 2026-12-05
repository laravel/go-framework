package queue

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
	"go.laravel.com/internal/scope"
)

type planApp struct{ cfg *config.Config }

func (a planApp) Config() *config.Config { return a.cfg }

func TestThePostgresPollReadsOnlyJobsThatAreDue(t *testing.T) {
	url := os.Getenv("LARAVEL_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("LARAVEL_TEST_POSTGRES_URL is not set")
	}
	conn, err := db.Open(db.Config{URL: url}, postgres.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	const table = "queueplan_jobs"
	cfg := &config.Config{}
	cfg.Queue.Connections = map[string]config.QueueConnection{"database": {Table: table}}
	cfg.Queue.Failed.Table = "queueplan_failed_jobs"
	cfg.Queue.Batches.Table, cfg.Queue.Batches.JobsTable = "queueplan_job_batches", "queueplan_job_batch_jobs"
	ctx := conn.Context(scope.With(t.Context(), planApp{cfg}))

	tables := []string{table, cfg.Queue.Failed.Table, cfg.Queue.Batches.Table, cfg.Queue.Batches.JobsTable}
	drop := func() {
		for _, name := range tables {
			if _, err := conn.Exec(context.WithoutCancel(ctx), "drop table if exists "+name); err != nil {
				t.Error(err)
			}
		}
	}
	drop()
	t.Cleanup(drop)
	if err := CreateTables(ctx); err != nil {
		t.Fatal(err)
	}

	// Many jobs that aren't due have the lowest ids, then one job is due.
	now := time.Now().UTC().Truncate(time.Second)
	insert := "insert into " + table + " (queue, payload, attempts, available_at, created_at) select 'default', 'p', 0, $1::timestamp + g * interval '1 second', $1 from generate_series(1, 5000) g"
	if _, err := conn.Exec(ctx, insert, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := NewDatabaseDriver(conn, table).Push(ctx, "default", []byte("due"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "analyze "+table); err != nil {
		t.Fatal(err)
	}

	sql, args, err := NewDatabaseDriver(conn, table).next(conn, "default", now.Add(time.Minute), "id").ToSQL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := db.Select[string](ctx, "explain "+sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "Index Cond") || !strings.Contains(plan, "available_at <=") ||
		strings.Contains(plan, "Seq Scan") || strings.Contains(plan, "Sort") {
		t.Errorf("the poll plan doesn't bound available_at in an index without sorting:\n%s\n%s", sql, plan)
	}
}
