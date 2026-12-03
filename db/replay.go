package db

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
)

// A replay is a query's result, read ahead, that database/sql reads back as
// *sql.Rows or a *sql.Row through the [rewrapped] pool. A transaction's
// QueryContext and QueryRowContext return one, since rows that the
// database still sends hold the transaction's connection, and other work in
// the transaction can't wait for a caller to close them. A replay with an
// err fails its query with it, for a *sql.Row that reports err.
type replay struct {
	sets []resultSet
	err  error
}

type resultSet struct {
	columns []string
	rows    [][]any
}

// read reads rows to the end, or only the first row when first is set,
// closes them, and returns their result sets.
func read(r *rows, first bool) (replay, error) {
	defer r.Close()

	var sets []resultSet
	for {
		columns, err := r.Columns()
		if err != nil {
			return replay{}, err
		}
		set := resultSet{columns: columns}
		for r.Next() {
			values, err := r.values(len(columns))
			if err != nil {
				return replay{}, err
			}
			set.rows = append(set.rows, values)
			if first {
				break
			}
		}
		if err := r.Err(); err != nil {
			return replay{}, err
		}
		sets = append(sets, set)
		if first || !r.NextResultSet() {
			break
		}
	}

	return replay{sets: sets}, r.Err()
}

// values scans the current row's n columns. Scanning into an any copies the
// bytes that the driver may reuse for its next row, and unlike a
// *driver.Value, an any takes a NULL.
func (r *rows) values(n int) ([]any, error) {
	values := make([]any, n)
	dests := make([]any, n)
	for i := range values {
		dests[i] = &values[i]
	}

	return values, r.Scan(dests...)
}

// rows returns the replay as *sql.Rows.
func (r replay) rows(ctx context.Context) (*sql.Rows, error) {
	return rewrapped().QueryContext(ctx, "", r)
}

// row returns the replay as a *sql.Row.
func (r replay) row(ctx context.Context) *sql.Row {
	return rewrapped().QueryRowContext(ctx, "", r)
}

func (r replay) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &replayRows{sets: r.sets}, nil
}

var errReplay = errors.New("db: replayed rows run no statements")

type replayRows struct {
	sets []resultSet
	next int
}

func (r *replayRows) Columns() []string { return r.sets[0].columns }

func (r *replayRows) Next(dest []driver.Value) error {
	if r.next == len(r.sets[0].rows) {
		return io.EOF
	}
	for i, value := range r.sets[0].rows[r.next] {
		dest[i] = value
	}
	r.next++

	return nil
}

func (r *replayRows) HasNextResultSet() bool { return len(r.sets) > 1 }

func (r *replayRows) NextResultSet() error {
	if len(r.sets) == 1 {
		return io.EOF
	}
	r.sets, r.next = r.sets[1:], 0

	return nil
}

func (r *replayRows) Close() error { return nil }

// A stream is a query's rows that database/sql reads back, as they arrive,
// as *sql.Rows through the [rewrapped] pool. QueryContext returns one
// outside a transaction, so closing the *sql.Rows closes rows, which ends
// the query's span once the caller has read what it needs.
type stream struct{ source *rows }

// rows returns the stream as *sql.Rows. The query's own rows already end
// when its context is canceled, with the cancellation as their error, so
// the stream's rows don't watch the context too: they would close first and
// end the query's span without its error.
func (s stream) rows() (*sql.Rows, error) {
	return rewrapped().QueryContext(context.Background(), "", s)
}

func (s stream) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	types, err := s.source.ColumnTypes()
	if err != nil {
		_ = s.source.Close()
		return nil, err
	}

	return &streamRows{rows: s.source, types: types}, nil
}

// streamRows reads a stream's rows. Once a result set ends, it moves to the
// next one, if any, so database/sql closes the rows after the last.
type streamRows struct {
	rows  *rows
	types []*sql.ColumnType
	// ended is set when the current result set has ended, and more when
	// another result set follows it.
	ended, more bool
}

func (r *streamRows) Columns() []string {
	columns := make([]string, len(r.types))
	for i, typ := range r.types {
		columns[i] = typ.Name()
	}

	return columns
}

func (r *streamRows) Next(dest []driver.Value) error {
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		r.ended, r.more = true, r.rows.NextResultSet()
		if err := r.rows.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	values, err := r.rows.values(len(dest))
	if err != nil {
		return err
	}
	for i, value := range values {
		dest[i] = value
	}

	return nil
}

func (r *streamRows) HasNextResultSet() bool { return r.more }

func (r *streamRows) NextResultSet() error {
	// A caller may move on before it reads the result set to its end.
	if !r.ended && !r.rows.NextResultSet() || r.ended && !r.more {
		return cmp.Or(r.rows.Err(), io.EOF)
	}
	r.ended, r.more = false, false
	types, err := r.rows.ColumnTypes()
	r.types = types

	return err
}

func (r *streamRows) ColumnTypeDatabaseTypeName(i int) string { return r.types[i].DatabaseTypeName() }

func (r *streamRows) ColumnTypeScanType(i int) reflect.Type { return r.types[i].ScanType() }

func (r *streamRows) ColumnTypeNullable(i int) (nullable, ok bool) { return r.types[i].Nullable() }

func (r *streamRows) ColumnTypeLength(i int) (int64, bool) { return r.types[i].Length() }

func (r *streamRows) ColumnTypePrecisionScale(i int) (precision, scale int64, ok bool) {
	return r.types[i].DecimalSize()
}

// Close closes the rows. When a caller's *sql.Rows sees its context canceled,
// it closes them before the query's own rows may have seen it, so rows that
// close before their last result set ends report the cancellation.
func (r *streamRows) Close() error {
	if !r.ended || r.more {
		return r.rows.closeWith(r.rows.ctx.Err())
	}

	return r.rows.Close()
}

// rewrapPool is the pool that replays and streams are read back through as
// *sql.Rows. Its connections hold no state: each query passes its replay or
// stream as its only argument. One long-lived pool keeps its connections
// idle between queries, where opening a pool per query also started and
// stopped the pool's opener goroutine. It opens when the package
// initializes, outside any synctest bubble, so its opener goroutine doesn't
// belong to the first bubble that queries.
var rewrapPool = newRewrapPool()

func newRewrapPool() *sql.DB {
	pool := sql.OpenDB(rewrapConnector{})
	// A connection costs nothing to keep, so keep one for each query that
	// can be reading rows at once rather than closing and reopening them.
	pool.SetMaxIdleConns(maxRewrapIdle)

	return pool
}

func rewrapped() *sql.DB { return rewrapPool }

const maxRewrapIdle = 1024

type rewrapConnector struct{}

func (rewrapConnector) Connect(context.Context) (driver.Conn, error) { return rewrapConn{}, nil }

func (c rewrapConnector) Driver() driver.Driver { return c }

func (rewrapConnector) Open(string) (driver.Conn, error) { return rewrapConn{}, nil }

type rewrapConn struct{}

// CheckNamedValue passes the replay or stream through to QueryContext as is.
func (rewrapConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (rewrapConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) == 1 {
		switch source := args[0].Value.(type) {
		case replay:
			if source.err != nil {
				return nil, source.err
			}
			return source.QueryContext(ctx, query, nil)
		case stream:
			return source.QueryContext(ctx, query, nil)
		}
	}

	return nil, errReplay
}

func (rewrapConn) Prepare(string) (driver.Stmt, error) { return nil, errReplay }

func (rewrapConn) Begin() (driver.Tx, error) { return nil, errReplay }

func (rewrapConn) Close() error { return nil }
