package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/numeric"
)

// Insert inserts one or more rows into the table. Every row must specify the
// exact same set of columns, or Insert returns an error before executing any
// SQL. Each column value uses one bound parameter (at most 65,535 per statement
// on PostgreSQL and MySQL, and 32,766 on SQLite), so split large batches across
// multiple calls.
func (q *Query) Insert(ctx context.Context, rows ...Values) error {
	_, err := q.insert(ctx, "insert into", "", rows)

	return err
}

// InsertOrIgnore inserts rows while skipping any that violate a unique
// constraint, returning the number of rows inserted.
func (q *Query) InsertOrIgnore(ctx context.Context, rows ...Values) (int64, error) {
	conn := q.conn(ctx)
	switch conn.dialect {
	case MySQL, MariaDB:
		return q.insert(ctx, "insert ignore into", "", rows)
	case SQLite:
		return q.insert(ctx, "insert or ignore into", "", rows)
	}

	return q.insert(ctx, "insert into", " on conflict do nothing", rows)
}

// InsertGetID inserts a single row and returns its generated integer id. On
// MySQL and MariaDB, id must be the table's auto-increment column.
func (q *Query) InsertGetID(ctx context.Context, values Values) (int64, error) {
	conn := q.conn(ctx)
	sql, args, err := q.insertSQL(conn, "insert into", []Values{values})
	if err != nil {
		return 0, err
	}

	if conn.dialect == Postgres {
		rows, err := conn.rows(ctx, statementHold, conn.rebind(sql+" returning "+conn.quote("id")), args...)
		if err != nil {
			return 0, err
		}
		var id int64
		err = scanOne(rows, &id, source{table: q.table})
		return id, err
	}

	result, err := conn.ExecContext(ctx, conn.rebind(sql), args...)
	if err != nil {
		return 0, err
	}

	return result.LastInsertId()
}

// Upsert inserts rows and updates existing rows that conflict on unique, which
// must match a unique index or primary key. update lists the columns to
// overwrite from each incoming row: a nil slice updates every column not in
// unique, while an empty non-nil slice leaves conflicting rows unchanged.
// Upsert returns the database's affected-row count (on MySQL and MariaDB, each
// updated row counts as two). To compute updated values with SQL expressions,
// use [Query.UpsertSet].
func (q *Query) Upsert(ctx context.Context, rows []Values, unique, update []string) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	rows = resolveRows(rows)
	if update == nil {
		for _, column := range slices.Sorted(maps.Keys(rows[0])) {
			if !slices.Contains(unique, column) {
				update = append(update, column)
			}
		}
	}
	sets := make([]upsertSet, len(update))
	for i, column := range update {
		sets[i] = upsertSet{column, Excluded(column)}
	}

	return q.upsert(ctx, rows, unique, sets)
}

// UpsertSet inserts rows and updates conflicting rows (matched by unique)
// using the expressions or values in set. Values in set may be [Expr] values
// that reference existing columns and incoming values via [Excluded]:
//
//	_, err := db.Table("page_views").UpsertSet(ctx,
//		[]db.Values{{"path": "/", "views": 1}},
//		[]string{"path"},
//		db.Values{"views": db.Raw("page_views.views + ?", db.Excluded("views"))},
//	)
//
// Qualify existing columns with the table name (as shown above) so PostgreSQL
// can distinguish them from incoming columns. An empty set leaves conflicting
// rows unchanged.
func (q *Query) UpsertSet(ctx context.Context, rows []Values, unique []string, set Values) (int64, error) {
	set = resolveValues(set)
	sets := make([]upsertSet, 0, len(set))
	for _, column := range slices.Sorted(maps.Keys(set)) {
		sets = append(sets, upsertSet{column, set[column]})
	}

	return q.upsert(ctx, rows, unique, sets)
}

// An upsertSet is a column an upsert sets on a row that exists, and its
// value.
type upsertSet struct {
	column string
	value  any
}

func (q *Query) upsert(ctx context.Context, rows []Values, unique []string, update []upsertSet) (int64, error) {
	conn := q.conn(ctx)
	if len(rows) == 0 {
		return 0, nil
	}
	sql, args, err := q.insertSQL(conn, "insert into", rows)
	if err != nil {
		return 0, err
	}

	sets := make([]string, len(update))
	for i, set := range update {
		value, err := conn.operand(set.value)
		if err != nil {
			return 0, err
		}
		value, err = conn.resolveExcluded(value)
		if err != nil {
			return 0, err
		}
		sets[i] = conn.quote(set.column) + " = " + value.SQL
		args = append(args, value.Args...)
	}

	switch {
	case len(update) == 0 && (conn.dialect == MySQL || conn.dialect == MariaDB):
		// MySQL can't do nothing on a duplicate, but setting a column to
		// itself changes nothing.
		noop := conn.quote(slices.Sorted(maps.Keys(rows[0]))[0])
		sql += " on duplicate key update " + noop + " = " + noop
	case len(update) == 0:
		sql += " on conflict (" + conn.quoteAll(unique) + ") do nothing"
	case conn.dialect == MySQL:
		sql += " as " + conn.quote(mysqlUpsertAlias) + " on duplicate key update " + strings.Join(sets, ", ")
	case conn.dialect == MariaDB:
		sql += " on duplicate key update " + strings.Join(sets, ", ")
	default:
		sql += " on conflict (" + conn.quoteAll(unique) + ") do update set " + strings.Join(sets, ", ")
	}

	result, err := conn.ExecContext(ctx, conn.rebind(sql), args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// mysqlUpsertAlias names the incoming row of a MySQL upsert, which MySQL
// reads in place of the deprecated values() function.
const mysqlUpsertAlias = "laravel_upsert"

// Excluded returns an [Expr] referencing column on the incoming row inside
// [Query.UpsertSet]'s set map. It compiles to excluded.column on PostgreSQL and
// SQLite, the aliased incoming column on MySQL, and values(column) on MariaDB.
// Binding Excluded in any other query returns an error.
func Excluded(column string) Expr {
	return Expr{SQL: "?", Args: []any{excluded(column)}}
}

// excluded stands for an upsert's incoming column until the upsert writes
// its SQL.
type excluded string

func (e excluded) Value() (driver.Value, error) {
	return nil, fmt.Errorf("db: db.Excluded(%q) names an upsert's incoming column, so it's only for Query.UpsertSet", string(e))
}

// resolveExcluded writes the SQL of each [Excluded] column in expr.
func (d *DB) resolveExcluded(expr Expr) (Expr, error) {
	if !slices.ContainsFunc(expr.Args, func(arg any) bool { _, ok := arg.(excluded); return ok }) {
		return expr, nil
	}
	args := slices.Clone(expr.Args)
	for i, arg := range args {
		column, ok := arg.(excluded)
		if !ok {
			continue
		}
		switch d.dialect {
		case MySQL:
			args[i] = Expr{SQL: d.quote(mysqlUpsertAlias + "." + string(column))}
		case MariaDB:
			args[i] = Expr{SQL: "values(" + d.quote(string(column)) + ")"}
		default:
			args[i] = Expr{SQL: d.quote("excluded." + string(column))}
		}
	}
	sql, args, err := expand(expr.SQL, args)

	return Expr{SQL: sql, Args: args}, err
}

func (q *Query) insert(ctx context.Context, verb, suffix string, rows []Values) (int64, error) {
	conn := q.conn(ctx)
	if len(rows) == 0 {
		return 0, nil
	}
	sql, args, err := q.insertSQL(conn, verb, rows)
	if err != nil {
		return 0, err
	}

	result, err := conn.ExecContext(ctx, conn.rebind(sql+suffix), args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

func (q *Query) insertSQL(conn *DB, verb string, rows []Values) (string, []any, error) {
	if err := q.writable(); err != nil {
		return "", nil, err
	}
	rows = resolveRows(rows)
	columns := slices.Sorted(maps.Keys(rows[0]))
	if len(columns) == 0 {
		return "", nil, errors.New("db: an insert needs at least one column")
	}

	var tuples []string
	var args []any
	for i, row := range rows {
		if len(row) != len(columns) {
			return "", nil, fmt.Errorf("db: every inserted row needs the same columns, but row %d has %d and row 0 has %d", i, len(row), len(columns))
		}
		marks := make([]string, len(columns))
		for j, column := range columns {
			value, ok := row[column]
			if !ok {
				return "", nil, fmt.Errorf("db: every inserted row needs the same columns, but row %d has no %s", i, column)
			}
			operand, err := conn.operand(value)
			if err != nil {
				return "", nil, err
			}
			marks[j] = operand.SQL
			args = append(args, operand.Args...)
		}
		tuples = append(tuples, "("+strings.Join(marks, ", ")+")")
	}

	sql := verb + " " + q.into(conn) + " (" + conn.quoteAll(columns) + ") values " + strings.Join(tuples, ", ")

	return sql, args, nil
}

// into returns the table an insert writes to. MySQL and MariaDB refuse an
// alias there, so they leave out the alias of a table such as "users as u".
func (q *Query) into(conn *DB) string {
	if name, _, ok := cutAlias(q.table); ok && (conn.dialect == MySQL || conn.dialect == MariaDB) {
		return conn.quote(name)
	}

	return conn.quote(q.table)
}

// InsertUsing inserts the rows selected by query into columns (in select order)
// or into all columns of the table when columns is empty, returning the number
// of inserted rows:
//
//	inactive := db.Table("users").Select("id", "email").Where("active", "=", false)
//	n, err := db.Table("archived_users").InsertUsing(ctx, []string{"user_id", "email"}, inactive)
func (q *Query) InsertUsing(ctx context.Context, columns []string, query *Query) (int64, error) {
	conn := q.conn(ctx)
	if err := q.writable(); err != nil {
		return 0, err
	}
	sql, args, err := query.compileSelect(conn)
	if err != nil {
		return 0, err
	}

	into := q.into(conn)
	if len(columns) > 0 {
		into += " (" + conn.quoteAll(columns) + ")"
	}

	result, err := conn.ExecContext(ctx, conn.rebind("insert into "+into+" "+sql), args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// Update updates all matching rows with values and returns the number of
// matched rows, including rows whose values were already equal. Values may be
// raw [Expr] expressions such as db.Raw("votes + 1").
//
// Keys containing a JSON path such as "options->language" update only that path
// within the JSON document while preserving other keys, encoding numbers,
// booleans, and strings with their JSON types. Update returns an error if the
// query has joins, groups, orders, limits, or offsets.
func (q *Query) Update(ctx context.Context, values Values) (int64, error) {
	conn := q.conn(ctx)
	values = resolveValues(values)
	if len(values) == 0 {
		return 0, nil
	}
	statement, args, err := q.updateSQL(conn, values)
	if err != nil {
		return 0, err
	}

	return q.exec(ctx, conn, statement, args)
}

// updateSQL returns the update statement that sets values on the matching
// rows.
func (q *Query) updateSQL(conn *DB, values Values) (string, []any, error) {
	// Writes to the keys of one JSON column set the column once.
	writes := map[string][]jsonWrite{}
	paths := map[string]jsonPath{}
	for column, value := range values {
		if !strings.Contains(column, "->") {
			continue
		}
		path, err := parseColumn(column)
		if err != nil {
			return "", nil, err
		}
		path.column = unqualified(path.column)
		paths[column] = path
		writes[path.column] = append(writes[path.column], jsonWrite{path.steps, value})
	}
	for _, w := range writes {
		slices.SortFunc(w, func(a, b jsonWrite) int { return strings.Compare(pathLiteral(a.steps), pathLiteral(b.steps)) })
	}

	var sets []string
	var args []any
	for _, column := range slices.Sorted(maps.Keys(values)) {
		sql, more, err := "", []any(nil), error(nil)
		if path, ok := paths[column]; ok {
			if writes[path.column] == nil {
				continue
			}
			sql, more, err = conn.dialect.jsonAssignment(path.column, writes[path.column])
			writes[path.column] = nil
		} else {
			var operand Expr
			operand, err = conn.operand(values[column])
			sql, more = conn.quote(unqualified(column))+" = "+operand.SQL, operand.Args
		}
		if err != nil {
			return "", nil, err
		}
		sets = append(sets, sql)
		args = append(args, more...)
	}

	return q.writeSQL(conn, "update "+conn.quote(q.table)+" set "+strings.Join(sets, ", "), args)
}

// unqualified returns a column without its table, as in votes for
// users.votes. PostgreSQL and SQLite refuse a table in an update's set
// clause, which names columns of the one table the update changes.
func unqualified(column string) string {
	return column[strings.LastIndex(column, ".")+1:]
}

// Increment atomically adds by to column on every matching row in the database
// and returns the number of matched rows. by may be any integer, float, or
// [numeric.Decimal] for exact arithmetic such as account balances:
//
//	_, err := db.Table("accounts").Where("id", "=", id).Increment(ctx, "balance", numeric.MustParse("25.00"))
func (q *Query) Increment[N Number](ctx context.Context, column string, by N) (int64, error) {
	conn := q.conn(ctx)
	return q.On(conn).Update(ctx, Values{column: Raw(conn.quote(column)+" + ?", by)})
}

// Decrement atomically subtracts by from column on every matching row in the
// database and returns the number of matched rows, mirroring [Query.Increment].
func (q *Query) Decrement[N Number](ctx context.Context, column string, by N) (int64, error) {
	conn := q.conn(ctx)
	return q.On(conn).Update(ctx, Values{column: Raw(conn.quote(column)+" - ?", by)})
}

// Number constrains the delta types accepted by [Query.Increment] and
// [Query.Decrement]: any integer, floating-point type, or [numeric.Decimal].
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64 | numeric.Decimal
}

// Delete removes every matching row and returns the number of deleted rows.
// Delete returns an error if the query has joins, groups, orders, limits, or
// offsets.
func (q *Query) Delete(ctx context.Context) (int64, error) {
	conn := q.conn(ctx)
	statement, args, err := q.writeSQL(conn, "delete from "+conn.quote(q.table), nil)
	if err != nil {
		return 0, err
	}

	return q.exec(ctx, conn, statement, args)
}

// Truncate deletes every row in the table and resets its auto-increment
// sequence.
func (q *Query) Truncate(ctx context.Context) error {
	conn := q.conn(ctx)
	err := q.writable()
	if err != nil {
		return err
	}
	table := q.table
	if name, _, ok := cutAlias(table); ok {
		table = name
	}
	switch conn.dialect {
	case Postgres:
		_, err = conn.ExecContext(ctx, "truncate table "+conn.quote(table)+" restart identity")
	case SQLite:
		_, err = conn.ExecContext(ctx, "delete from "+conn.quote(table))
		if err == nil {
			// sqlite_sequence exists only once a table has an autoincrement
			// column, so its absence isn't an error.
			_, _ = conn.ExecContext(ctx, "delete from sqlite_sequence where name = ?", table)
		}
	default:
		_, err = conn.ExecContext(ctx, "truncate table "+conn.quote(table))
	}

	return err
}

// writeSQL returns an update or delete statement with the query's
// conditions.
func (q *Query) writeSQL(conn *DB, statement string, args []any) (string, []any, error) {
	switch err := q.writable(); {
	case err != nil:
		return "", nil, err
	case len(q.joins) > 0 || len(q.groups) > 0 || len(q.havings) > 0 || len(q.orders) > 0 || q.limit != nil || q.offset > 0:
		return "", nil, errors.New("db: an update or delete can't have joins, groups, an order, or a limit: filter by a subquery instead, such as WhereIn(\"id\", subquery)")
	}

	if len(q.wheres) > 0 {
		sql, whereArgs, err := conditionSQL(conn, q.wheres)
		if err != nil {
			return "", nil, err
		}
		statement += " where " + sql
		args = append(args, whereArgs...)
	}

	return statement, args, nil
}

// exec runs a statement and returns how many rows it affected.
func (q *Query) exec(ctx context.Context, conn *DB, statement string, args []any) (int64, error) {
	result, err := conn.ExecContext(ctx, conn.rebind(statement), args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// writable returns why the query can't write rows, or nil.
func (q *Query) writable() error {
	if q.err != nil {
		return q.err
	}
	if q.from != nil {
		return fmt.Errorf("db: the query reads the subquery %s, so it can't insert, update, or delete rows", q.table)
	}

	return nil
}

// UpdateOrInsert updates rows matching attributes with values, or inserts a new
// row combining attributes and values when no row matches:
//
//	err := db.Table("users").UpdateOrInsert(ctx, db.Values{"email": "taylor@laravel.com"}, db.Values{"name": "Taylor"})
//
// Because UpdateOrInsert checks existence before writing, concurrent callers
// can both insert a row. Use [Query.Upsert] backed by a unique index when
// atomic deduplication is required.
func (q *Query) UpdateOrInsert(ctx context.Context, attributes, values Values) error {
	conn := q.conn(ctx)
	values = resolveValues(values)
	matching := q.grouped().On(conn.Writer())
	for _, column := range slices.Sorted(maps.Keys(attributes)) {
		matching = matching.Where(column, "=", attributes[column])
	}

	exists, err := matching.Exists(ctx)
	if err != nil || exists && len(values) == 0 {
		return err
	}
	if exists {
		_, err = matching.Update(ctx, values)
		return err
	}

	row := make(Values, len(attributes)+len(values))
	maps.Copy(row, attributes)
	maps.Copy(row, values)

	return q.On(conn).Insert(ctx, row)
}

// InsertReturning inserts rows and returns the stored rows (including defaults
// and generated keys) scanned as T: a struct or scalar for the first row, or a
// slice type such as []Post for all inserted rows. It returns the columns
// chosen with [Query.Select], or all columns by default:
//
//	post, err := db.Table("posts").InsertReturning[Post](ctx, db.Values{"title": "Hello"})
//	posts, err := db.Table("posts").InsertReturning[[]Post](ctx, row1, row2)
//
// InsertReturning works on PostgreSQL, SQLite, and MariaDB. It returns an error
// on MySQL or when rows is empty.
func (q *Query) InsertReturning[T any](ctx context.Context, rows ...Values) (T, error) {
	value := zeroReturning[T]()
	err := q.InsertReturningInto(ctx, &value, rows...)

	return value, err
}

// InsertReturningInto inserts rows and scans the stored rows into dst,
// following the same scanning rules as [Query.InsertReturning].
func (q *Query) InsertReturningInto(ctx context.Context, dst any, rows ...Values) error {
	conn := q.conn(ctx)
	if len(rows) == 0 {
		return errors.New("db: InsertReturning needs at least one row")
	}
	sql, args, err := q.insertSQL(conn, "insert into", rows)
	if err != nil {
		return err
	}

	return q.returning(ctx, conn, "insert", sql, args, dst)
}

// UpdateReturning updates matching rows like [Query.Update] and returns the
// updated rows scanned as T, following the same scanning rules as
// [Query.InsertReturning]. When T is a struct or scalar and no row matches,
// UpdateReturning returns a [*NotFoundError]. It works on PostgreSQL and
// SQLite, and returns an error on MySQL, MariaDB, or when values is empty:
//
//	post, err := db.Table("posts").WhereEq("id", id).UpdateReturning[Post](ctx, db.Values{"votes": 10})
func (q *Query) UpdateReturning[T any](ctx context.Context, values Values) (T, error) {
	value := zeroReturning[T]()
	err := q.UpdateReturningInto(ctx, &value, values)

	return value, err
}

// UpdateReturningInto updates matching rows like [Query.Update] and scans the
// updated rows into dst, following the same scanning rules as
// [Query.UpdateReturning].
func (q *Query) UpdateReturningInto(ctx context.Context, dst any, values Values) error {
	conn := q.conn(ctx)
	values = resolveValues(values)
	if len(values) == 0 {
		return errors.New("db: UpdateReturning needs at least one column to update")
	}
	sql, args, err := q.updateSQL(conn, values)
	if err != nil {
		return err
	}

	return q.returning(ctx, conn, "update", sql, args, dst)
}

func zeroReturning[T any]() T {
	var value T
	rv := reflect.ValueOf(&value).Elem()
	if rv.Kind() == reflect.Slice && rv.Type() != bytesType {
		rv.Set(reflect.MakeSlice(rv.Type(), 0, 0))
	}

	return value
}

type optionalValue interface {
	OptionalValue() (any, bool)
}

// resolveValues returns values with any optional values (such as
// validation.Sometimes) unwrapped when present and omitted when absent.
func resolveValues(values Values) Values {
	resolved, cloned := values, false
	for column, value := range values {
		opt, ok := value.(optionalValue)
		if !ok {
			continue
		}
		if !cloned {
			resolved, cloned = maps.Clone(values), true
		}
		if rv := reflect.ValueOf(value); rv.Kind() == reflect.Pointer && rv.IsNil() {
			delete(resolved, column)
			continue
		}
		if inner, present := opt.OptionalValue(); present {
			resolved[column] = inner
		} else {
			delete(resolved, column)
		}
	}

	return resolved
}

func resolveRows(rows []Values) []Values {
	var out []Values
	for i, row := range rows {
		resolved := resolveValues(row)
		if len(resolved) != len(row) || out != nil {
			if out == nil {
				out = slices.Clone(rows)
			}
			out[i] = resolved
			continue
		}
		for column, value := range row {
			if _, ok := value.(optionalValue); ok {
				if out == nil {
					out = slices.Clone(rows)
				}
				out[i] = resolved
				break
			}
			_ = column
		}
	}
	if out != nil {
		return out
	}

	return rows
}

// DeleteReturning deletes matching rows and returns the deleted rows scanned
// as T, following the same scanning rules as [Query.InsertReturning]. When T
// is a struct or scalar and no row matches, DeleteReturning returns a
// [*NotFoundError]. It works on PostgreSQL, SQLite, and MariaDB, and returns
// an error on MySQL:
//
//	deleted, err := db.Table("posts").WhereLt("votes", 0).DeleteReturning[[]Post](ctx)
func (q *Query) DeleteReturning[T any](ctx context.Context) (T, error) {
	value := zeroReturning[T]()
	err := q.DeleteReturningInto(ctx, &value)

	return value, err
}

// DeleteReturningInto deletes matching rows and scans the deleted rows into
// dst, following the same scanning rules as [Query.DeleteReturning].
func (q *Query) DeleteReturningInto(ctx context.Context, dst any) error {
	conn := q.conn(ctx)
	sql, args, err := q.writeSQL(conn, "delete from "+conn.quote(q.table), nil)
	if err != nil {
		return err
	}

	return q.returning(ctx, conn, "delete", sql, args, dst)
}

// returning runs a write with a returning clause of the query's columns,
// and scans the rows it returns into dst.
func (q *Query) returning(ctx context.Context, conn *DB, verb, statement string, args []any, dst any) error {
	if d := conn.dialect; d == MySQL || d == MariaDB && verb == "update" {
		return fmt.Errorf("db: %s has no returning clause for %s statements: run the %[2]s, then read the rows", databaseName(d), verb)
	}

	columns, err := compile(conn, fragments(q.columns))
	if err != nil {
		return err
	}
	clause := " returning *"
	for i, column := range columns {
		if i == 0 {
			clause = " returning "
		} else {
			clause += ", "
		}
		clause += column.SQL
		args = append(args, column.Args...)
	}

	rows, err := conn.rows(ctx, statementHold, conn.rebind(statement+clause), args...)
	if err != nil {
		return err
	}
	if target := reflect.TypeOf(dst); target.Kind() == reflect.Pointer && target.Elem().Kind() == reflect.Slice && target.Elem() != bytesType {
		return scanAll(rows, dst, q.source(conn))
	}

	return scanOne(rows, dst, q.source(conn))
}

var bytesType = reflect.TypeFor[[]byte]()

// databaseName returns the dialect's database as people write it.
func databaseName(d Dialect) string {
	return map[Dialect]string{Postgres: "PostgreSQL", MySQL: "MySQL", MariaDB: "MariaDB", SQLite: "SQLite"}[d]
}
