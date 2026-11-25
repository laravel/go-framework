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

// Insert inserts rows. Every row must have the same columns. Each value is
// one bound parameter, and a statement may bind at most 65,535 on PostgreSQL
// and MySQL and 32,766 on SQLite, so split a larger insert into several calls.
func (q *Query) Insert(ctx context.Context, rows ...Values) error {
	_, err := q.insert(ctx, "insert into", "", rows)

	return err
}

// InsertOrIgnore inserts rows, skipping the ones that would break a unique
// index, and returns how many it inserted.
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

// InsertGetID inserts a row and returns its integer id column. On MySQL and
// MariaDB, id must be the table's auto-increment column.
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

// Upsert inserts rows, and updates the rows that already exist instead.
// unique names the columns that identify a row, which need a unique index,
// and update names the columns to update from the incoming row. Nil update
// updates every column that isn't in unique, and an empty update leaves the
// rows that exist as they are. It returns the rows affected as the database
// counts them, which on MySQL and MariaDB is two for each row it updates.
// To compute the new values instead, such as to add to a count, use
// [Query.UpsertSet].
func (q *Query) Upsert(ctx context.Context, rows []Values, unique, update []string) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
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

// UpsertSet inserts rows, and sets the columns of set on the rows that
// already exist instead, as [Query.Upsert] does. A value of set may be an
// [Expr] that refers to the row's current columns, and to the incoming
// row's with [Excluded]. For example, this upsert counts a page's views,
// adding the incoming count to the stored one:
//
//	_, err := db.Table("page_views").UpsertSet(ctx,
//		[]db.Values{{"path": "/", "views": 1}},
//		[]string{"path"},
//		db.Values{"views": db.Raw("page_views.views + ?", db.Excluded("views"))},
//	)
//
// Qualify the current row's columns with the table's name, as the example
// does, since PostgreSQL can't tell an unqualified column from the incoming
// one. An empty set leaves the rows that exist as they are.
func (q *Query) UpsertSet(ctx context.Context, rows []Values, unique []string, set Values) (int64, error) {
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

// Excluded returns the value that an upsert's incoming row holds for
// column, for a value of [Query.UpsertSet]'s set. It's excluded.column on
// PostgreSQL and SQLite, and the incoming row's column on MySQL and
// MariaDB. Any other query that binds it fails.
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

// InsertUsing inserts the rows another query reads, into the columns,
// in the order the query selects them, or into every column of the table
// when columns is empty, and returns how many it inserted:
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

// Update sets the columns of every matching row and returns how many rows
// matched, including rows that already held the values. A value may be an
// [Expr], such as db.Raw("votes + 1").
//
// A column with a JSON path, such as "options->language", sets that key
// of the column's document and keeps its other keys. Values are written as
// JSON, so a number stays a number.
func (q *Query) Update(ctx context.Context, values Values) (int64, error) {
	conn := q.conn(ctx)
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

// Increment adds by to the column of every matching row, in the database,
// so two requests that increment at once don't overwrite each other. It
// returns how many rows matched. by may be any integer or float, or a
// [numeric.Decimal] for an exact amount, such as a balance:
//
//	_, err := db.Table("accounts").Where("id", "=", id).Increment(ctx, "balance", numeric.MustParse("25.00"))
func (q *Query) Increment[N Number](ctx context.Context, column string, by N) (int64, error) {
	conn := q.conn(ctx)
	return q.On(conn).Update(ctx, Values{column: Raw(conn.quote(column)+" + ?", by)})
}

// Decrement subtracts by from the column of every matching row, as
// [Query.Increment] adds to it.
func (q *Query) Decrement[N Number](ctx context.Context, column string, by N) (int64, error) {
	conn := q.conn(ctx)
	return q.On(conn).Update(ctx, Values{column: Raw(conn.quote(column)+" - ?", by)})
}

// Number is an amount that [Query.Increment] and [Query.Decrement] add or
// subtract: an integer, a float, or an exact [numeric.Decimal].
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64 | numeric.Decimal
}

// Delete deletes every matching row and returns how many it deleted.
func (q *Query) Delete(ctx context.Context) (int64, error) {
	conn := q.conn(ctx)
	statement, args, err := q.writeSQL(conn, "delete from "+conn.quote(q.table), nil)
	if err != nil {
		return 0, err
	}

	return q.exec(ctx, conn, statement, args)
}

// Truncate deletes every row of the table and resets its auto-increment
// counter.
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

// UpdateOrInsert updates the rows that match attributes with values, or
// inserts attributes and values together as a row when none match:
//
//	err := db.Table("users").UpdateOrInsert(ctx, db.Values{"email": "taylor@laravel.com"}, db.Values{"name": "Taylor"})
//
// It checks, then writes, so two requests at the same moment can both
// insert. Use [Query.Upsert], with a unique index, when that matters.
func (q *Query) UpdateOrInsert(ctx context.Context, attributes, values Values) error {
	conn := q.conn(ctx)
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

	row := maps.Clone(attributes)
	maps.Copy(row, values)

	return q.On(conn).Insert(ctx, row)
}

// InsertReturning inserts rows and scans them, as the database stored
// them with their defaults and generated keys, into dst: a pointer to a
// slice for every row, or to a struct or a single value for the first. It
// reads the columns the query selects, or every column:
//
//	var post Post
//	err := db.Table("posts").InsertReturning(ctx, &post, db.Values{"title": "Hello"})
//
// It runs on PostgreSQL, SQLite, and MariaDB, whose insert has a returning
// clause. MySQL's doesn't, so it fails there.
func (q *Query) InsertReturning(ctx context.Context, dst any, rows ...Values) error {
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

// UpdateReturning updates the matching rows, as [Query.Update] does, and
// scans them as they are after the update into dst, as
// [Query.InsertReturning] does. With a struct, no matching row is a
// [*NotFoundError]. It runs on PostgreSQL and SQLite.
func (q *Query) UpdateReturning(ctx context.Context, dst any, values Values) error {
	conn := q.conn(ctx)
	if len(values) == 0 {
		return errors.New("db: UpdateReturning needs at least one column to update")
	}
	sql, args, err := q.updateSQL(conn, values)
	if err != nil {
		return err
	}

	return q.returning(ctx, conn, "update", sql, args, dst)
}

// DeleteReturning deletes the matching rows and scans them as they were
// into dst, as [Query.InsertReturning] does. With a struct, no matching
// row is a [*NotFoundError]. It runs on PostgreSQL, SQLite, and MariaDB.
func (q *Query) DeleteReturning(ctx context.Context, dst any) error {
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

	columns, err := compile(conn, q.columns)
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
