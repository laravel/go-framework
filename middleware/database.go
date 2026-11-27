package middleware

import (
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/web"
)

// PreventStaleDatabaseReads uses the primary for the default database
// connection when the same session recently wrote to it. Add it after
// [StartSession] on both the routes that write and the routes that read:
//
//	m.Web.Append(middleware.PreventStaleDatabaseReads{})
//
// The middleware tracks INSERT, UPDATE, DELETE, REPLACE, MERGE, and TRUNCATE
// statements run through Laravel's database connection. Writes in a
// transaction count when it commits. Queries executed through the raw pool
// or a *sql.Stmt aren't tracked.
// [db.Config.Sticky] still controls reads in the request that made the write.
type PreventStaleDatabaseReads struct {
	// Window is how long new requests use the primary after a request that
	// wrote finishes. A nonpositive window uses two seconds.
	Window time.Duration
}

const databaseWrittenAt = "_laravel_database_written_at"

// Handle uses the session's last write to choose where to read, then updates
// the session if the request made a write.
func (m PreventStaleDatabaseReads) Handle(r *web.Request, next web.Next) *web.Response {
	pool := scope.Get[interface{ DB() *db.DB }](r, "middleware.PreventStaleDatabaseReads").DB().Pool()
	if pool == nil {
		return next(r)
	}
	window := m.Window
	if window <= 0 {
		window = 2 * time.Second
	}
	session := r.Session()
	last, found := session.Value[time.Time](databaseWrittenAt)
	ctx, writes := scope.WatchDatabaseWrites(r.Context(), pool, found && scope.Now(r).Before(last.Add(window)))

	res := next(r.WithContext(ctx))
	if writes.Written.Load() {
		session.Put(databaseWrittenAt, scope.Now(r))
	}

	return res
}
