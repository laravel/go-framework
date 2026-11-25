package db_test

import (
	"context"
	"net/url"
	"os"
	"testing"

	"go.laravel.com/db"
)

// replicated opens a connection whose writer is the MySQL server and whose
// read replica is the MariaDB server. Each server's dbtest_servers table
// holds its own name, so a read shows which one answered.
func replicated(t *testing.T, sticky bool) *db.DB {
	t.Helper()

	writerURL, readerURL := os.Getenv("LARAVEL_TEST_MYSQL_URL"), os.Getenv("LARAVEL_TEST_MARIADB_URL")
	if writerURL == "" || readerURL == "" {
		t.Skip("LARAVEL_TEST_MYSQL_URL and LARAVEL_TEST_MARIADB_URL name the writer and the replica")
	}
	reader, err := url.Parse(readerURL)
	if err != nil {
		t.Fatal(err)
	}
	for name, u := range map[string]string{"writer": writerURL, "replica": readerURL} {
		server := open(t, u)
		ctx := t.Context()
		for _, statement := range []string{"drop table if exists dbtest_servers", "create table dbtest_servers (name varchar(20))"} {
			if _, err := server.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Table("dbtest_servers").On(server).Insert(ctx, db.Values{"name": name}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = server.Exec(context.Background(), "drop table if exists dbtest_servers") })
	}

	conn, err := db.Open(db.Config{URL: writerURL, ReadHosts: []string{reader.Host}, Sticky: sticky}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func server(t *testing.T, ctx context.Context, conn *db.DB) string {
	t.Helper()

	names, err := db.Table("dbtest_servers").On(conn).Pluck[string](ctx, "name")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("dbtest_servers is empty")
	}

	return names[0]
}

func TestReadsGoToTheReplicaAndWritesToTheWriter(t *testing.T) {
	conn := replicated(t, false)
	ctx := db.TrackWrites(t.Context())

	if got := server(t, ctx, conn); got != "replica" {
		t.Errorf("a select ran on the %s, want the replica", got)
	}
	if _, err := db.Table("dbtest_servers").On(conn).Update(ctx, db.Values{"name": "written"}); err != nil {
		t.Fatal(err)
	}
	if got := server(t, ctx, conn); got != "replica" {
		t.Errorf("without Sticky, a select after a write ran on the %s, want the replica", got)
	}
	if got := server(t, ctx, conn.Writer()); got != "written" {
		t.Errorf("Writer() read %q, want the writer's updated row", got)
	}

	err := db.Transaction(conn.Context(ctx), func(ctx context.Context) error {
		if got := server(t, ctx, db.From(ctx)); got != "written" {
			t.Errorf("a select in a transaction read %q, want the writer's row", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	locks := map[string]*db.Query{
		"LockForUpdate": db.Table("dbtest_servers").On(conn).LockForUpdate(),
		"SharedLock":    db.Table("dbtest_servers").On(conn).SharedLock(),
		"SkipLocked":    db.Table("dbtest_servers").On(conn).SkipLocked(),
		"NoWait":        db.Table("dbtest_servers").On(conn).SharedLock().NoWait(),
	}
	for name, locked := range locks {
		names, err := locked.Pluck[string](ctx, "name")
		if err != nil || len(names) != 1 || names[0] != "written" {
			t.Errorf("%s outside a transaction read %v (%v), want the writer's row", name, names, err)
		}
	}
	var name string
	if err := conn.SelectOne(ctx, &name, "with servers as (select name from dbtest_servers) select name from servers"); err != nil || name != "written" {
		t.Errorf("a with query read %q (%v), want the writer's row, since a with clause may write", name, err)
	}

	if got := server(t, db.ReadFromWriter(t.Context()), conn); got != "written" {
		t.Errorf("after ReadFromWriter, a select read %q, want the writer's row", got)
	}
}

func TestStickyReadsUseTheWriterAfterAWriteInTheSameContext(t *testing.T) {
	conn := replicated(t, true)
	request, other := db.TrackWrites(t.Context()), db.TrackWrites(t.Context())

	if got := server(t, request, conn); got != "replica" {
		t.Errorf("before a write, a select ran on the %s, want the replica", got)
	}
	if _, err := db.Table("dbtest_servers").On(conn).Update(request, db.Values{"name": "written"}); err != nil {
		t.Fatal(err)
	}
	if got := server(t, request, conn); got != "written" {
		t.Errorf("after a write, a select read %q, want the writer's row", got)
	}
	if got := server(t, other, conn); got != "replica" {
		t.Errorf("another request's select ran on the %s, want the replica", got)
	}
	if got := server(t, t.Context(), conn); got != "replica" {
		t.Errorf("a select without a tracked context ran on the %s, want the replica", got)
	}

	transaction := db.TrackWrites(t.Context())
	err := db.Transaction(conn.Context(transaction), func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := server(t, transaction, conn); got != "written" {
		t.Errorf("after a transaction, a select read %q, want the writer's row", got)
	}
}

func TestReadHostsNeedAServersURL(t *testing.T) {
	_, err := db.Open(db.Config{URL: "sqlite::memory:", ReadHosts: []string{"replica-1"}}, drivers...)
	if err == nil {
		t.Error("read hosts on SQLite opened, want an error")
	}
}
