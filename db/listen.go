package db

import (
	"context"
	"time"
)

// ExecutedQuery describes a query that completed without error, passed to a
// [Listener].
type ExecutedQuery struct {
	// SQL is the query sent to the database with dialect placeholders. Bound
	// parameter values are excluded so secrets stay out of listener logs.
	SQL string
	// Duration is the elapsed time until the query completed, or until its
	// rows closed for a query that returns rows.
	Duration time.Duration
	// Dialect is the SQL dialect of the connection that ran the query.
	Dialect Dialect
	// Connection is the configured name of the connection, such as "default"
	// or "reporting". It is empty when [Config.Name] is unset.
	Connection string
}

// Listener is invoked after every query that completes without error, receiving
// the query's context and metadata. Use a listener to log slow queries or
// collect metrics:
//
//	func(ctx context.Context, q db.ExecutedQuery) {
//		if q.Duration > 500*time.Millisecond {
//			slog.WarnContext(ctx, "slow query", "sql", q.SQL, "duration", q.Duration)
//		}
//	}
//
// The listener runs synchronously before the query returns, or once its rows
// close, so keep its work brief.
type Listener func(ctx context.Context, q ExecutedQuery)

// listen calls the connection's listener for a query that started at
// start.
func (d *DB) listen(ctx context.Context, query string, start time.Time) {
	if d.listener != nil {
		d.listener(ctx, ExecutedQuery{SQL: query, Duration: time.Since(start), Dialect: d.dialect, Connection: d.name})
	}
}
