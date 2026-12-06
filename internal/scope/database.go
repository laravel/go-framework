package scope

import (
	"context"
	"database/sql"
	"sync/atomic"
)

// DatabaseCommitObserver marks an AfterCommit registration that observes a
// successful commit even when an earlier callback returns an error.
type DatabaseCommitObserver struct{ context.Context }

type databaseWritesKey struct{}

// DatabaseWrites tracks writes to one connection during a request. It also
// tells the connection to use its primary when an earlier request wrote.
type DatabaseWrites struct {
	pool           *sql.DB
	ReadFromWriter bool
	Written        atomic.Bool
}

// WatchDatabaseWrites starts tracking writes to pool in the returned context.
func WatchDatabaseWrites(ctx context.Context, pool *sql.DB, readFromWriter bool) (context.Context, *DatabaseWrites) {
	writes := &DatabaseWrites{pool: pool, ReadFromWriter: readFromWriter}

	return context.WithValue(ctx, databaseWritesKey{}, writes), writes
}

// DatabaseWritesFor returns the request's write tracker if it watches pool.
func DatabaseWritesFor(ctx context.Context, pool *sql.DB) *DatabaseWrites {
	writes, _ := ctx.Value(databaseWritesKey{}).(*DatabaseWrites)
	if writes != nil && writes.pool == pool {
		return writes
	}

	return nil
}
