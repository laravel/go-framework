package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"
)

// statements is the pool that a transaction's PrepareContext prepares
// statements on. Its connections are a [preparer], so the *sql.Stmt that
// PrepareContext returns runs each query on the transaction in turn. The
// pool opens with the first statement and closes when the transaction
// ends. Outside a transaction, PrepareContext prepares on the connection's
// own pool of preparers, [database.preparing].
type statements struct {
	mu     sync.Mutex
	pool   *sql.DB
	closed bool
}

// open returns the pool for the transaction d, opening it the first time.
func (s *statements) open(d *DB) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrTransactionEnded
	}
	if s.pool == nil {
		s.pool = sql.OpenDB(preparer{d})
	}

	return s.pool, nil
}

func (s *statements) close() {
	s.mu.Lock()
	pool := s.pool
	s.closed = true
	s.mu.Unlock()
	if pool != nil {
		_ = pool.Close()
	}
}

// A preparer is a connection of a pool that PrepareContext prepares
// statements on, so each query that a statement runs is logged, traced, and
// listened to like the connection's others. A transaction's preparer
// prepares each statement on the transaction, while the transaction's turn
// is its own, and the connection's prepares it on the connection's pool.
type preparer struct{ db *DB }

func (p preparer) Connect(context.Context) (driver.Conn, error) { return p, nil }

func (p preparer) Driver() driver.Driver { return p }

func (p preparer) Open(string) (driver.Conn, error) { return p, nil }

func (p preparer) Prepare(query string) (driver.Stmt, error) {
	return p.PrepareContext(context.Background(), query)
}

func (p preparer) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if p.db.tx == nil {
		p.db.wrote(ctx)
		stmt, err := p.db.run(ctx, func(ctx context.Context) (*sql.Stmt, error) {
			return p.db.pool.PrepareContext(ctx, query)
		})
		if err != nil {
			return nil, err
		}
		return prepared{db: p.db, stmt: stmt, sql: query}, nil
	}
	release, err := p.db.hold(ctx, statementHold)
	if err != nil {
		return nil, err
	}
	defer release()
	p.db.guard(ctx)
	stmt, err := p.db.tx.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}

	return prepared{db: p.db, stmt: stmt, sql: query}, nil
}

var errPrepared = errors.New("db: a prepared statement's connection only runs the statement")

func (preparer) Begin() (driver.Tx, error) { return nil, errPrepared }

func (preparer) Close() error { return nil }

// CheckNamedValue passes every value to the transaction's statement as it
// is, for the database's own driver to convert.
func (preparer) CheckNamedValue(*driver.NamedValue) error { return nil }

// A prepared is a statement on a transaction or a connection's pool. On a
// transaction, each of its queries takes the transaction's turn, and a query
// reads its rows before it lets go of it. On the pool, a query's rows stream
// like [DB.QueryContext]'s.
type prepared struct {
	db   *DB
	stmt *sql.Stmt
	sql  string
}

func (s prepared) NumInput() int { return -1 }

// Close closes a statement on the pool. A transaction's statement closes
// when the transaction ends, once its connection is free.
func (s prepared) Close() error {
	if s.db.tx != nil {
		return nil
	}

	return s.stmt.Close()
}

func (s prepared) Exec([]driver.Value) (driver.Result, error) { return nil, errPrepared }

func (s prepared) Query([]driver.Value) (driver.Rows, error) { return nil, errPrepared }

// hold takes the transaction's turn, if the statement is on one.
func (s prepared) hold(ctx context.Context) (func(), error) {
	if s.db.tx == nil {
		return func() {}, nil
	}

	return s.db.hold(ctx, statementHold)
}

func (s prepared) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	release, err := s.hold(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	s.db.guard(ctx)
	params := values(args)
	result, err := s.db.run(ctx, func(ctx context.Context) (sql.Result, error) {
		return s.stmt.ExecContext(ctx, params...)
	})
	s.db.recordWrite(ctx, s.sql, err)
	s.db.recordAbort(s.sql, err)
	release()

	return result, s.db.finish(ctx, s.sql, start, err)
}

func (s prepared) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	release, err := s.hold(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	s.db.guard(ctx)
	params := values(args)
	sqlRows, err := s.db.run(ctx, func(ctx context.Context) (*sql.Rows, error) {
		return s.stmt.QueryContext(ctx, params...)
	})
	if err != nil {
		s.db.recordAbort(s.sql, err)
		release()
		return nil, s.db.finish(ctx, s.sql, start, err)
	}
	s.db.recordWrite(ctx, s.sql, nil)
	r := &rows{Rows: sqlRows, ctx: ctx, db: s.db, sql: s.sql, start: start, release: release}
	if s.db.tx == nil {
		return stream{r}.QueryContext(ctx, "", nil)
	}
	replayed, err := read(r, false)
	if err != nil {
		return nil, err
	}

	return &replayRows{sets: replayed.sets}, nil
}

// values returns the arguments that database/sql passed a statement, to
// pass on to the statement it wraps.
func values(args []driver.NamedValue) []any {
	out := make([]any, len(args))
	for i, arg := range args {
		out[i] = arg.Value
		if arg.Name != "" {
			out[i] = sql.Named(arg.Name, arg.Value)
		}
	}

	return out
}
