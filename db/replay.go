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
// *sql.Rows or a *sql.Row through a connector of its own. A transaction's
// QueryContext and QueryRowContext return one, since rows that the
// database still sends hold the transaction's connection, and other work in
// the transaction can't wait for a caller to close them. A replay with an
// err fails to connect with it, for a *sql.Row that reports err.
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
			// Scanning into an any copies the bytes that the driver may
			// reuse for its next row.
			values := make([]any, len(columns))
			dests := make([]any, len(columns))
			for i := range values {
				dests[i] = &values[i]
			}
			if err := r.Scan(dests...); err != nil {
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

// rows returns the replay as *sql.Rows.
func (r replay) rows(ctx context.Context) (*sql.Rows, error) {
	pool := sql.OpenDB(r)
	defer pool.Close()

	return pool.QueryContext(ctx, "")
}

// row returns the replay as a *sql.Row.
func (r replay) row(ctx context.Context) *sql.Row {
	pool := sql.OpenDB(r)
	defer pool.Close()

	return pool.QueryRowContext(ctx, "")
}

func (r replay) Connect(context.Context) (driver.Conn, error) {
	if r.err != nil {
		return nil, r.err
	}

	return r, nil
}

func (r replay) Driver() driver.Driver { return r }

func (r replay) Open(string) (driver.Conn, error) { return r.Connect(context.Background()) }

func (r replay) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &replayRows{sets: r.sets}, nil
}

var errReplay = errors.New("db: replayed rows run no statements")

func (replay) Prepare(string) (driver.Stmt, error) { return nil, errReplay }

func (replay) Begin() (driver.Tx, error) { return nil, errReplay }

func (replay) Close() error { return nil }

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
// as *sql.Rows through a connector of its own. QueryContext returns one
// outside a transaction, so closing the *sql.Rows closes rows, which ends
// the query's span once the caller has read what it needs.
type stream struct{ source *rows }

// rows returns the stream as *sql.Rows. The query's own rows already end
// when its context is canceled, with the cancellation as their error, so
// the stream's rows don't watch the context too: they would close first and
// end the query's span without its error.
func (s stream) rows() (*sql.Rows, error) {
	pool := sql.OpenDB(s)
	defer pool.Close()

	return pool.QueryContext(context.Background(), "")
}

func (s stream) Connect(context.Context) (driver.Conn, error) { return s, nil }

func (s stream) Driver() driver.Driver { return s }

func (s stream) Open(string) (driver.Conn, error) { return s, nil }

func (s stream) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	types, err := s.source.ColumnTypes()
	if err != nil {
		_ = s.source.Close()
		return nil, err
	}

	return &streamRows{rows: s.source, types: types}, nil
}

func (stream) Prepare(string) (driver.Stmt, error) { return nil, errReplay }

func (stream) Begin() (driver.Tx, error) { return nil, errReplay }

func (stream) Close() error { return nil }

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
	// Scanning into an any copies the bytes that the driver may reuse for
	// its next row. Scanning into a *driver.Value would refuse a NULL.
	values := make([]any, len(dest))
	dests := make([]any, len(dest))
	for i := range values {
		dests[i] = &values[i]
	}
	if err := r.rows.Scan(dests...); err != nil {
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
