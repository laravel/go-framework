package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
)

// A Source runs a connection's queries itself instead of as SQL, such as
// against a document store or an HTTP API. A [Driver] returns one from its
// Open with [OpenSource]:
//
//	func (d apiDriver) Open(cfg db.Config) (*sql.DB, db.Dialect, error) {
//		return db.OpenSource(newClient(cfg)), db.SQLite, nil
//	}
//
// Queries and models then read and write through the Source: Get, First,
// Find, Pluck, Exists, Count, and Paginate call Select (or Count), and
// Insert, InsertGetID, Update, and Delete call the Source's writes. Each
// receives the query as a [Plan]. A Source that can't run a plan, such as
// one with Unplanned parts or a [ConditionRaw], returns an error that says
// why.
//
// Laravel scans the rows a Source returns as it scans a database's, with the
// Dialect that Open returns: SQLite's reads times written as text, as APIs
// write them. Query listeners and traces see the SQL the query would have
// run, and Select receives that SQL in the plan's SQL and Args. Aggregates
// other than Count reach Select with the plan's Aggregate set. Statements
// written as SQL, such as [DB.Exec], migrations, and [Query.Upsert], return
// an error unless the Source is a [SQLRunner].
type Source interface {
	// Select returns the rows that plan matches, with plan's Columns, or
	// every column when it names none.
	Select(ctx context.Context, plan Plan) (driver.Rows, error)
	// Insert stores rows in table. The result's LastInsertId is the id of
	// the last row inserted, which InsertGetID returns.
	Insert(ctx context.Context, table string, rows []Values) (driver.Result, error)
	// Update sets values on the rows that plan matches. The result's
	// RowsAffected is how many it changed.
	Update(ctx context.Context, plan Plan, values Values) (driver.Result, error)
	// Delete removes the rows that plan matches. The result's RowsAffected
	// is how many it removed.
	Delete(ctx context.Context, plan Plan) (driver.Result, error)
}

// A Counter is a [Source] that counts the rows a plan matches without
// reading them, as an API that reports a list's total can. Count calls it,
// and a Source that isn't a Counter counts the rows Select returns.
type Counter interface {
	Count(ctx context.Context, plan Plan) (int64, error)
}

// A Returner is a [Source] whose writes return the rows they wrote, as an
// API's responses to them do. InsertReturning, UpdateReturning, and
// DeleteReturning call it, as models' Create and Update do on the SQLite
// and PostgreSQL dialects. The rows have the plan's Columns, or every
// column when it names none.
type Returner interface {
	InsertReturning(ctx context.Context, plan Plan, rows []Values) (driver.Rows, error)
	UpdateReturning(ctx context.Context, plan Plan, values Values) (driver.Rows, error)
	DeleteReturning(ctx context.Context, plan Plan) (driver.Rows, error)
}

// A SQLRunner is a [Source] that also runs statements written as SQL, which
// have no [Plan]: those of [DB.Exec] and [DB.Select], migrations, schema
// inspection, and writes such as [Query.Upsert] and [Query.Truncate]. A
// Source that isn't a SQLRunner refuses them.
type SQLRunner interface {
	QuerySQL(ctx context.Context, query string, args []any) (driver.Rows, error)
	ExecSQL(ctx context.Context, query string, args []any) (driver.Result, error)
}

// OpenSource returns a pool whose connections run queries through src, for
// a [Driver] to return from Open.
func OpenSource(src Source) *sql.DB {
	return sql.OpenDB(sourceConnector{src})
}

// sourceOf returns the Source that runs pool's queries, or nil when pool
// runs SQL.
func sourceOf(pool *sql.DB) Source {
	if pool == nil {
		return nil
	}
	if d, ok := pool.Driver().(sourceDriver); ok {
		return d.src
	}

	return nil
}

// A sourceOp is what a statement on a Source's connection does, which the
// query that runs it carries in its context, since the statement's SQL
// only describes it.
type sourceOp struct {
	kind  sourceOpKind
	plan  Plan
	table string
	rows  []Values
	set   Values
}

type sourceOpKind int

const (
	sourceSelect sourceOpKind = iota
	sourceCount
	sourceInsert
	sourceUpdate
	sourceDelete
)

type sourceOpKey struct{}

// withSourceOp returns ctx carrying op, when conn runs its queries through
// a Source.
func (d *DB) withSourceOp(ctx context.Context, op sourceOp) context.Context {
	if d.source == nil {
		return ctx
	}

	return context.WithValue(ctx, sourceOpKey{}, &op)
}

// errNoSQL is why a Source's connection refuses a statement written as SQL.
func errNoSQL(query string) error {
	return fmt.Errorf("db: the connection runs queries through a db.Source, which doesn't run SQL such as %q", query)
}

type sourceConnector struct{ src Source }

func (c sourceConnector) Connect(context.Context) (driver.Conn, error) {
	return sourceConn(c), nil
}

func (c sourceConnector) Driver() driver.Driver { return sourceDriver(c) }

type sourceDriver struct{ src Source }

func (d sourceDriver) Open(string) (driver.Conn, error) { return sourceConn(d), nil }

type sourceConn struct{ src Source }

var (
	_ driver.QueryerContext     = sourceConn{}
	_ driver.ExecerContext      = sourceConn{}
	_ driver.ConnBeginTx        = sourceConn{}
	_ driver.NamedValueChecker  = sourceConn{}
	_ driver.SessionResetter    = sourceConn{}
	_ driver.ConnPrepareContext = sourceConn{}
)

func (sourceConn) Prepare(query string) (driver.Stmt, error) { return nil, errNoSQL(query) }

func (sourceConn) PrepareContext(_ context.Context, query string) (driver.Stmt, error) {
	return nil, errNoSQL(query)
}

func (sourceConn) Close() error { return nil }

func (sourceConn) ResetSession(context.Context) error { return nil }

// Begin starts a transaction that does nothing: a Source has none, as an
// API has none, so code that wraps its writes in [DB.Transaction] runs.
func (sourceConn) Begin() (driver.Tx, error) { return sourceTx{}, nil }

func (sourceConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return sourceTx{}, nil
}

// CheckNamedValue passes every value through: the statement's arguments
// aren't sent anywhere, since the Source reads the plan.
func (sourceConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c sourceConn) QueryContext(ctx context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	op, _ := ctx.Value(sourceOpKey{}).(*sourceOp)
	if op == nil {
		if runner, ok := c.src.(SQLRunner); ok {
			return runner.QuerySQL(ctx, query, values(named))
		}
		return nil, errNoSQL(query)
	}
	op.plan.SQL, op.plan.Args = query, values(named)

	switch op.kind {
	case sourceSelect:
		return c.src.Select(ctx, op.plan)
	case sourceCount:
		n, err := c.count(ctx, op.plan)
		if err != nil {
			return nil, err
		}
		return &valueRows{column: "aggregate", value: n}, nil
	}

	// A write that returns its rows.
	returner, ok := c.src.(Returner)
	if !ok {
		return nil, fmt.Errorf("db: the connection's db.Source doesn't return the rows it writes, which %q reads: implement db.Returner", query)
	}
	switch op.kind {
	case sourceInsert:
		return returner.InsertReturning(ctx, op.plan, op.rows)
	case sourceUpdate:
		return returner.UpdateReturning(ctx, op.plan, op.set)
	case sourceDelete:
		return returner.DeleteReturning(ctx, op.plan)
	}

	return nil, errNoSQL(query)
}

func (c sourceConn) count(ctx context.Context, plan Plan) (int64, error) {
	if counter, ok := c.src.(Counter); ok {
		return counter.Count(ctx, plan)
	}

	// Read the rows the count counts.
	plan.Aggregate, plan.SQL, plan.Args = nil, "", nil
	rows, err := c.src.Select(ctx, plan)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var n int64
	dest := make([]driver.Value, len(rows.Columns()))
	for {
		err := rows.Next(dest)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return 0, err
		}
		n++
	}
}

func (c sourceConn) ExecContext(ctx context.Context, query string, named []driver.NamedValue) (driver.Result, error) {
	op, _ := ctx.Value(sourceOpKey{}).(*sourceOp)
	if op == nil {
		// Nested transactions write savepoints, which a Source, having no
		// transactions, has nothing to do for.
		if isSavepoint(query) {
			return driver.RowsAffected(0), nil
		}
		if runner, ok := c.src.(SQLRunner); ok {
			return runner.ExecSQL(ctx, query, values(named))
		}
		return nil, errNoSQL(query)
	}
	op.plan.SQL, op.plan.Args = query, values(named)

	switch op.kind {
	case sourceInsert:
		return c.src.Insert(ctx, op.table, op.rows)
	case sourceUpdate:
		return c.src.Update(ctx, op.plan, op.set)
	case sourceDelete:
		return c.src.Delete(ctx, op.plan)
	}

	return nil, errNoSQL(query)
}

func isSavepoint(query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))

	return strings.HasPrefix(query, "savepoint ") || strings.HasPrefix(query, "release ") || strings.HasPrefix(query, "rollback to ")
}

type sourceTx struct{}

func (sourceTx) Commit() error   { return nil }
func (sourceTx) Rollback() error { return nil }

// valueRows is one row of one column, such as a count.
type valueRows struct {
	column string
	value  driver.Value
	read   bool
}

func (r *valueRows) Columns() []string { return []string{r.column} }
func (r *valueRows) Close() error      { return nil }

func (r *valueRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.value

	return nil
}
