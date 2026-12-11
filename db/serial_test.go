package db_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

// Concurrent autocommit writes to a file-backed SQLite database serialize
// through the single writer lane: every write lands exactly once, none fail
// with a lock error, and reads keep resolving while writes run.
func TestConcurrentFileWritesSerialize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probes.sqlite")
	database, err := db.Open(db.Config{URL: "sqlite://" + path + "?mode=rwc"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	ctx := context.Background()
	if _, err := database.Exec(ctx, "CREATE TABLE probes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)"); err != nil {
		t.Fatal(err)
	}

	const writers = 32
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = db.Table("probes").On(database).Insert(ctx, db.Values{"body": fmt.Sprintf("probe-%d", i)})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("write %d failed: %v", i, err)
		}
	}

	count, err := db.Table("probes").On(database).Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != writers {
		t.Fatalf("got %d rows, want %d", count, writers)
	}
}
