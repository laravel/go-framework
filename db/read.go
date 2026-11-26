package db

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
)

// ToSQL compiles the query into a SELECT statement for ctx's dialect and
// returns the SQL string along with its bound argument values without executing
// the query.
func (q *Query) ToSQL(ctx context.Context) (string, []any, error) {
	conn := q.conn(ctx)
	sql, args, err := q.compileSelect(conn)
	values := make([]any, len(args))
	for i, arg := range args {
		if c, ok := arg.(clock); ok {
			arg = c.value(ctx)
		}
		values[i] = arg
	}

	return conn.rebind(sql), values, err
}

// compileSelect writes the select statement with ? placeholders.
func (q *Query) compileSelect(conn *DB) (string, []any, error) {
	d := conn.dialect
	if q.err != nil {
		return "", nil, q.err
	}
	if len(q.unions) > 0 {
		return q.compileUnion(conn)
	}
	if q.limitPer != "" && (q.limit != nil || q.offset > 0) {
		return q.compileLimitPer(conn)
	}

	sql, args, err := q.compileBody(conn)
	if err != nil {
		return "", nil, err
	}
	order, args, err := orderSQL(conn, q.orders, q.groups, args)

	return sql + order + q.limitSQL(d) + q.lockSQL(d), args, err
}

// compileUnion writes the query and the queries it adds with Union, each
// in parentheses, then the query's order and limit, which apply to every
// row. SQLite refuses a union of parenthesized queries, so it selects from
// each as a subquery.
func (q *Query) compileUnion(conn *DB) (string, []any, error) {
	d := conn.dialect
	if q.lock != "" || q.limitPer != "" {
		return "", nil, errors.New("db: a query with a union can't lock its rows or use LimitPer")
	}
	open := "("
	if d == SQLite {
		open = "select * from ("
	}

	first, args, err := q.compileBody(conn)
	if err != nil {
		return "", nil, err
	}
	sql := open + first + ")"
	for _, u := range q.unions {
		member, memberArgs, err := u.query.compileSelect(conn)
		if err != nil {
			return "", nil, err
		}
		if u.all {
			sql += " union all "
		} else {
			sql += " union "
		}
		sql += open + member + ")"
		args = append(args, memberArgs...)
	}
	order, args, err := orderSQL(conn, unionOrders(q.orders), nil, args)

	return sql + order + q.limitSQL(d), args, err
}

// unionOrders returns orders with each column named without its table,
// since a union's rows have no table to sort by.
func unionOrders(orders []order) []order {
	orders = slices.Clone(orders)
	for i, o := range orders {
		column := withoutTable(o.column)
		if column == o.column {
			continue
		}
		direction := " asc"
		if o.desc {
			direction = " desc"
		}
		orders[i].sql = func(conn *DB) (Expr, error) {
			sql, err := conn.dialect.ordered(column)
			return Expr{SQL: sql + direction}, err
		}
	}

	return orders
}

// orderSQL returns the order by clause, and args with its values added.
func orderSQL(conn *DB, orders []order, groups []string, args []any) (string, []any, error) {
	exprs, err := compiledOrders(conn, orders, groups)
	var sb strings.Builder
	for i, order := range exprs {
		if i == 0 {
			sb.WriteString(" order by ")
		} else {
			sb.WriteString(", ")
		}
		sb.WriteString(order.SQL)
		args = append(args, order.Args...)
	}

	return sb.String(), args, err
}

// compiledOrders writes each order. A JSON path that the query groups by
// sorts by the grouped expression, the path's text, since PostgreSQL and
// MySQL refuse to sort a group by its JSON value.
func compiledOrders(conn *DB, orders []order, groups []string) ([]Expr, error) {
	exprs := make([]Expr, len(orders))
	for i, o := range orders {
		sql := o.sql
		if strings.Contains(o.column, "->") && slices.Contains(groups, o.column) {
			sql = func(conn *DB) (Expr, error) {
				column, err := conn.dialect.column(o.column)
				if o.desc {
					return Expr{SQL: column + " desc"}, err
				}
				return Expr{SQL: column + " asc"}, err
			}
		}
		var err error
		if exprs[i], err = sql(conn); err != nil {
			return nil, err
		}
	}

	return exprs, nil
}

// compile writes each fragment for the dialect.
func compile(conn *DB, fragments []fragment) ([]Expr, error) {
	exprs := make([]Expr, len(fragments))
	for i, f := range fragments {
		var err error
		if exprs[i], err = f(conn); err != nil {
			return nil, err
		}
	}

	return exprs, nil
}

// compileBody writes the select statement up to its having clause.
func (q *Query) compileBody(conn *DB) (string, []any, error) {
	d := conn.dialect
	columns, err := compile(conn, q.columns)
	if err != nil {
		return "", nil, err
	}
	joins, err := compile(conn, q.joins)
	if err != nil {
		return "", nil, err
	}

	var sb strings.Builder
	var args []any
	sb.WriteString("select ")
	if q.distinct {
		sb.WriteString("distinct ")
	}
	if len(columns) == 0 {
		sb.WriteString("*")
	}
	for i, column := range columns {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(column.SQL)
		args = append(args, column.Args...)
	}
	if q.from == nil {
		sb.WriteString(" from " + d.Quote(q.table))
	} else {
		from, err := q.from(conn)
		if err != nil {
			return "", nil, err
		}
		sb.WriteString(" from " + from.SQL)
		args = append(args, from.Args...)
	}

	for _, join := range joins {
		sb.WriteString(" " + join.SQL)
		args = append(args, join.Args...)
	}
	if len(q.wheres) > 0 {
		sql, whereArgs, err := conditionSQL(conn, q.wheres)
		if err != nil {
			return "", nil, err
		}
		sb.WriteString(" where " + sql)
		args = append(args, whereArgs...)
	}
	for i, column := range q.groups {
		group, err := d.column(column)
		if err != nil {
			return "", nil, err
		}
		if i == 0 {
			sb.WriteString(" group by ")
		} else {
			sb.WriteString(", ")
		}
		sb.WriteString(group)
	}
	if len(q.havings) > 0 {
		sql, havingArgs, err := conditionSQL(conn, q.havings)
		if err != nil {
			return "", nil, err
		}
		sb.WriteString(" having " + sql)
		args = append(args, havingArgs...)
	}

	return sb.String(), args, nil
}

// compileLimitPer numbers each group's rows in the query's order, and keeps
// the rows whose numbers fall in the limit and offset.
func (q *Query) compileLimitPer(conn *DB) (string, []any, error) {
	d := conn.dialect
	partition, err := d.column(q.limitPer)
	if err != nil {
		return "", nil, err
	}
	orders, err := compiledOrders(conn, q.orders, q.groups)
	if err != nil {
		return "", nil, err
	}
	columns, err := compile(conn, q.columns)
	if err != nil {
		return "", nil, err
	}
	over := "partition by " + partition
	var orderArgs []any
	for i, order := range orders {
		if i == 0 {
			over += " order by "
		} else {
			over += ", "
		}
		over += order.SQL
		orderArgs = append(orderArgs, order.Args...)
	}

	// The outer select names the query's columns, so a read of one column,
	// such as Pluck's, doesn't read laravel_row too. Whole tables and raw
	// expressions can't be named, so their rows have it.
	outer := []string{}
	for _, column := range columns {
		name := column.SQL
		if _, alias, ok := cutAlias(name); ok {
			name = alias
		} else if i := strings.LastIndex(name, "."); i >= 0 {
			name = name[i+1:]
		}
		if name == "*" || strings.ContainsAny(name, "( ") {
			outer = []string{}
			break
		}
		outer = append(outer, name)
	}
	if len(outer) == 0 {
		outer = []string{"*"}
	}

	inner := q.clone()
	inner.limitPer, inner.limit, inner.offset, inner.orders, inner.lock, inner.wait = "", nil, 0, nil, "", ""
	if len(inner.columns) == 0 {
		table := q.table
		if _, alias, ok := cutAlias(table); ok {
			table = alias
		}
		inner.columns = []fragment{quoted(table, ".*")}
	}
	inner.columns = append(inner.columns, fixed("row_number() over ("+over+") as laravel_row", orderArgs...))
	sql, args, err := inner.compileSelect(conn)

	var rows []string
	if q.offset > 0 {
		rows = append(rows, fmt.Sprintf("laravel_row > %d", q.offset))
	}
	if q.limit != nil {
		rows = append(rows, fmt.Sprintf("laravel_row <= %d", q.offset+*q.limit))
	}

	return "select " + strings.Join(outer, ", ") + " from (" + sql + ") as laravel_table where " + strings.Join(rows, " and ") + " order by laravel_row", args, err
}

func conditionSQL(conn *DB, conditions []condition) (string, []any, error) {
	var sb strings.Builder
	var args []any
	for i, c := range conditions {
		if i > 0 {
			sb.WriteString(" " + c.boolean + " ")
		}
		expr, err := c.sql(conn)
		if err != nil {
			return "", nil, err
		}
		sb.WriteString(expr.SQL)
		args = append(args, expr.Args...)
	}

	return sb.String(), args, nil
}

func (q *Query) limitSQL(d Dialect) string {
	switch {
	case q.limit != nil && q.offset > 0:
		return fmt.Sprintf(" limit %d offset %d", *q.limit, q.offset)
	case q.limit != nil:
		return fmt.Sprintf(" limit %d", *q.limit)
	case q.offset > 0 && d == SQLite:
		return fmt.Sprintf(" limit -1 offset %d", q.offset)
	case q.offset > 0 && (d == MySQL || d == MariaDB):
		return fmt.Sprintf(" limit 18446744073709551615 offset %d", q.offset)
	case q.offset > 0:
		return fmt.Sprintf(" offset %d", q.offset)
	}

	return ""
}

func (q *Query) lockSQL(d Dialect) string {
	lock := " for share"
	switch {
	case q.lock == "" || d == SQLite:
		return ""
	case q.lock == "update":
		lock = " for update"
	case d == MariaDB:
		lock = " lock in share mode"
	}
	if q.wait != "" {
		lock += " " + q.wait
	}

	return lock
}

// source returns where the query's rows come from. A query reads every
// column when it names none, or only whole tables, as in posts.*.
func (q *Query) source(conn *DB) source {
	columns, _ := compile(conn, q.columns)
	every := !slices.ContainsFunc(columns, func(column Expr) bool {
		return column.SQL != "*" && !strings.HasSuffix(column.SQL, ".*")
	})

	return source{table: q.table, everyColumn: every}
}

// query runs the query on conn, holding a transaction's level as kind, and
// returns its rows and where they come from.
func (q *Query) query(ctx context.Context, kind holdKind) (*rows, source, error) {
	conn := q.conn(ctx)
	sql, args, err := q.compileSelect(conn)
	if err != nil {
		return nil, source{}, err
	}
	rows, err := conn.rows(ctx, kind, conn.rebind(sql), args...)

	return rows, q.source(conn), err
}

// Get executes the query and scans every matching row into dst, which must be
// a pointer to a slice of structs or scalar values. Get panics if dst is not a
// pointer to a slice.
func (q *Query) Get(ctx context.Context, dst any) error {
	rows, source, err := q.query(ctx, statementHold)
	if err != nil {
		return err
	}

	return scanAll(rows, dst, source)
}

// First executes the query with a limit of 1 and scans the first matching row
// into dst, which must be a pointer to a struct or scalar value. If no row
// matches, First returns a [*NotFoundError], which maps to HTTP 404.
func (q *Query) First(ctx context.Context, dst any) error {
	rows, source, err := q.Limit(1).query(ctx, statementHold)
	if err != nil {
		return err
	}

	return scanOne(rows, dst, source)
}

// Find looks up the row whose id column equals id and scans it into dst. If no
// row matches, Find returns a [*NotFoundError].
func (q *Query) Find(ctx context.Context, dst any, id any) error {
	return q.grouped().Where(q.qualify("id"), "=", id).First(ctx, dst)
}

// grouped returns q with its conditions in parentheses, so a condition
// added after them applies to every row they match, even when they use or.
func (q *Query) grouped() *Query {
	if len(q.wheres) == 0 {
		return q
	}
	c := q.clone()
	c.wheres = []condition{{"and", parenthesized(q.wheres)}}

	return c
}

// qualify prefixes a column with the table, or its alias, when the query
// joins other tables and the column doesn't name a table of its own.
func (q *Query) qualify(column string) string {
	if len(q.joins) == 0 || strings.Contains(column, ".") {
		return column
	}
	if _, alias, ok := cutAlias(q.table); ok {
		return alias + "." + column
	}

	return q.table + "." + column
}

// Sole scans the sole matching row into dst, which must be a pointer. It
// returns a [*NotFoundError] when no rows match, a [*MultipleRowsError] when
// more than one row matches, and panics if dst is not a pointer.
func (q *Query) Sole(ctx context.Context, dst any) error {
	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer {
		panic(fmt.Sprintf("db: Sole needs a pointer, but it was given %T", dst))
	}

	rows := reflect.New(reflect.SliceOf(target.Elem().Type()))
	if err := q.Limit(2).Get(ctx, rows.Interface()); err != nil {
		return err
	}
	switch rows.Elem().Len() {
	case 0:
		return &NotFoundError{Table: q.table}
	case 1:
		target.Elem().Set(rows.Elem().Index(0))
		return nil
	}

	return &MultipleRowsError{Table: q.table}
}

// Value fetches a single column from the first matching row and returns it as
// V. If no row matches, Value returns a [*NotFoundError]. Use a pointer type
// such as *string when the column may be NULL:
//
//	email, err := db.Table("users").Where("name", "=", "Taylor").Value[string](ctx, "email")
func (q *Query) Value[V any](ctx context.Context, column string) (V, error) {
	var value V
	err := q.only(column).First(ctx, &value)

	return value, err
}

// Pluck fetches a single column from every matching row and returns the values
// as a slice of V:
//
//	titles, err := db.Table("posts").OrderBy("title").Pluck[string](ctx, "title")
func (q *Query) Pluck[V any](ctx context.Context, column string) ([]V, error) {
	values := []V{}
	err := q.only(column).Get(ctx, &values)

	return values, err
}

// only returns the query that reads column of q's rows. Each query of a
// union reads the columns it selects, so a union's column is read from
// its rows, which name it without a table, and the union's order and
// limit move outside them.
func (q *Query) only(column string) *Query {
	if len(q.unions) == 0 {
		return q.Reselect(column)
	}

	inner := q.clone()
	inner.orders, inner.limit, inner.offset = nil, nil, 0
	outer := TableSub(inner, "laravel_union").Select(withoutTable(column))
	outer.db = q.db
	for _, o := range q.orders {
		if o.column == "" {
			outer = outer.order(o)
		} else {
			outer = outer.orderBy(withoutTable(o.column), o.desc)
		}
	}
	outer.limit, outer.offset = q.limit, q.offset

	return outer
}

// Exists reports whether at least one row matches the query.
func (q *Query) Exists(ctx context.Context) (bool, error) {
	conn := q.conn(ctx)
	c := q.clone()
	c.columns, c.orders = []fragment{fixed("1")}, nil
	sql, args, err := c.Limit(1).compileSelect(conn)
	if len(q.unions) > 0 {
		var inner string
		inner, args, err = q.compileSelect(conn)
		sql = "select 1 from (" + inner + ") as laravel_union limit 1"
	}
	if err != nil {
		return false, err
	}

	rows, err := conn.rows(ctx, statementHold, conn.rebind(sql), args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	exists := rows.Next()

	return exists, rows.Err()
}

// Count returns the number of matching rows. When the query uses
// [Query.GroupBy], [Query.Distinct], [Query.Limit], or [Query.Union], Count
// returns the number of rows the query itself would produce (such as the number
// of groups).
func (q *Query) Count(ctx context.Context) (int, error) {
	var count int
	err := q.aggregate(ctx, "count(*)", "", &count)

	return count, err
}

// CountDistinct returns the number of distinct non-null values in column across
// matching rows:
//
//	buyers, err := db.Table("orders").CountDistinct(ctx, "user_id")
func (q *Query) CountDistinct(ctx context.Context, column string) (int, error) {
	var count int
	err := q.aggregate(ctx, "count(distinct %s)", column, &count)

	return count, err
}

// Sum returns the sum of column across matching rows as V, or 0 when no rows
// match:
//
//	votes, err := db.Table("posts").Where("user_id", "=", 42).Sum[int64](ctx, "votes")
//
// Scan decimal columns into a [numeric.Decimal] to preserve exact precision.
func (q *Query) Sum[V any](ctx context.Context, column string) (V, error) {
	return aggregated[V](ctx, q, "coalesce(sum(%s), 0)", column)
}

// Avg returns the average of column across matching rows as V. Because an empty
// result averages to SQL NULL, use a pointer type such as *float64 when no rows
// may match.
func (q *Query) Avg[V any](ctx context.Context, column string) (V, error) {
	return aggregated[V](ctx, q, "avg(%s)", column)
}

// Min returns the minimum value of column across matching rows as V. Use a
// pointer type when no rows may match so SQL NULL scans as nil.
func (q *Query) Min[V any](ctx context.Context, column string) (V, error) {
	return aggregated[V](ctx, q, "min(%s)", column)
}

// Max returns the maximum value of column across matching rows as V. Use a
// pointer type when no rows may match so SQL NULL scans as nil:
//
//	highest, err := db.Table("posts").Max[*int64](ctx, "votes")
func (q *Query) Max[V any](ctx context.Context, column string) (V, error) {
	return aggregated[V](ctx, q, "max(%s)", column)
}

func aggregated[V any](ctx context.Context, q *Query, format, column string) (V, error) {
	var value V
	err := q.aggregate(ctx, format, column, &value)

	return value, err
}

// aggregate runs the function that format writes, with column in place of
// its %s, over the matching rows. A query that groups, reads distinct rows,
// limits them, or has a union is aggregated as a subquery.
func (q *Query) aggregate(ctx context.Context, format, column string, dst any) error {
	conn := q.conn(ctx)
	c := q.clone()
	c.orders = nil
	// PostgreSQL refuses to lock the rows of an aggregate.
	c.lock, c.wait = "", ""

	fn, columnSQL := format, ""
	if column != "" {
		var err error
		if columnSQL, err = conn.dialect.column(column); err != nil {
			return err
		}
		fn = fmt.Sprintf(format, columnSQL)
	}

	var sql string
	var args []any
	var err error
	if len(q.groups) > 0 || q.distinct || q.limit != nil || q.offset > 0 || len(q.unions) > 0 {
		c.orders = q.orders
		if column == "" && len(q.columns) == 0 && len(q.havings) == 0 && !q.distinct && len(q.unions) == 0 {
			// A row or group counts once whatever it reads, and reading
			// every column fails on a grouped query and, on MySQL, on a join
			// whose tables share a column name.
			c.columns = []fragment{fixed("1")}
		}
		outer := fn
		switch {
		case column == "":
		case len(q.columns) == 0 && len(q.groups) == 0 && len(q.havings) == 0 && !q.distinct && len(q.unions) == 0:
			// Reading every column fails on MySQL for a join whose tables
			// share a column name.
			c.columns = []fragment{fixed(columnSQL + " as laravel_value")}
			outer = fmt.Sprintf(format, "laravel_value")
		default:
			// The subquery's rows name the column without a table, which
			// may be any table of the query, its joins, or its unions.
			unqualified, err := conn.dialect.column(withoutTable(column))
			if err != nil {
				return err
			}
			outer = fmt.Sprintf(format, unqualified)
		}
		inner, innerArgs, innerErr := c.compileSelect(conn)
		sql, args, err = "select "+outer+" from ("+inner+") as laravel_aggregate", innerArgs, innerErr
		if fn == "count(*)" {
			sql = "select count(*) from (" + inner + ") as laravel_aggregate"
		}
	} else {
		c.columns = []fragment{fixed(fn)}
		sql, args, err = c.compileSelect(conn)
	}
	if err != nil {
		return err
	}

	rows, err := conn.rows(ctx, statementHold, conn.rebind(sql), args...)
	if err != nil {
		return err
	}

	return scanOne(rows, dst, source{table: q.table})
}

// withoutTable returns column without its table, as votes for posts.votes,
// keeping a JSON path, as in options->language.
func withoutTable(column string) string {
	name, path := column, ""
	if i := strings.Index(column, "->"); i >= 0 {
		name, path = column[:i], column[i:]
	}

	return name[strings.LastIndex(name, ".")+1:] + path
}

// ChunkByID iterates over matching rows in slices of at most size, ordered by
// ascending key. Because each page filters past the previous page's last key,
// the loop body can safely update or delete rows without skipping records:
//
//	inactive := db.Table("users").Where("active", "=", false)
//	for users, err := range inactive.ChunkByID[User](ctx, 100, "id") {
//		if err != nil {
//			return err
//		}
//		// ...
//	}
//
// The query must select key, and T must expose a field for it. On joined
// queries, an unqualified key resolves against the base table; qualify it (such
// as "posts.id") to key on another table. ChunkByID replaces any existing
// ORDER BY clauses while respecting the query's overall limit and offset.
// Breaking out of the loop stops fetching further pages.
func (q *Query) ChunkByID[T any](ctx context.Context, size int, key string) iter.Seq2[[]T, error] {
	return q.ChunkByIDFunc(ctx, size, key, getRows[T])
}

// ChunkByIDFunc iterates in key-ordered pages like [Query.ChunkByID], calling
// get to load each page's rows.
func (q *Query) ChunkByIDFunc[T any](ctx context.Context, size int, key string, get func(context.Context, *Query) ([]T, error)) iter.Seq2[[]T, error] {
	return q.chunkByID(ctx, size, key, false, get)
}

// ChunkByIDDesc iterates over matching rows in slices of at most size in
// descending key order, otherwise behaving like [Query.ChunkByID].
func (q *Query) ChunkByIDDesc[T any](ctx context.Context, size int, key string) iter.Seq2[[]T, error] {
	return q.chunkByID(ctx, size, key, true, getRows[T])
}

// ChunkByIDDescFunc iterates in descending key-ordered pages like
// [Query.ChunkByIDDesc], calling get to load each page's rows.
func (q *Query) ChunkByIDDescFunc[T any](ctx context.Context, size int, key string, get func(context.Context, *Query) ([]T, error)) iter.Seq2[[]T, error] {
	return q.chunkByID(ctx, size, key, true, get)
}

func (q *Query) chunkByID[T any](ctx context.Context, size int, key string, desc bool, get func(context.Context, *Query) ([]T, error)) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		base := q.grouped()
		after := ">"
		if desc {
			after = "<"
		}
		var remaining *int
		if q.limit != nil {
			remaining = new(*q.limit)
		}
		var last any
		for {
			n := size
			if remaining != nil {
				n = min(n, *remaining)
			}
			if n == 0 {
				return
			}
			page := base.clone()
			page.orders = nil
			page = page.Limit(n).orderBy(q.qualify(key), desc)
			if last != nil {
				// The key condition already skips the rows before this page.
				page = page.Offset(0).Where(q.qualify(key), after, last)
			}

			rows, err := get(ctx, page)
			if err != nil {
				yield(nil, err)
				return
			}
			if len(rows) == 0 {
				return
			}

			next, err := keyOf(rows[len(rows)-1], key)
			if err != nil {
				yield(nil, err)
				return
			}
			if !yield(rows, nil) || len(rows) < n {
				return
			}
			if remaining != nil {
				*remaining -= n
			}
			last = next
		}
	}
}

// LazyByID fetches rows in pages of size like [Query.ChunkByID] and yields
// each row individually.
func (q *Query) LazyByID[T any](ctx context.Context, size int, key string) iter.Seq2[T, error] {
	return rowByRow(q.ChunkByID[T](ctx, size, key))
}

// LazyByIDDesc fetches rows in descending pages of size like
// [Query.ChunkByIDDesc] and yields each row individually.
func (q *Query) LazyByIDDesc[T any](ctx context.Context, size int, key string) iter.Seq2[T, error] {
	return rowByRow(q.ChunkByIDDesc[T](ctx, size, key))
}

// rowByRow yields each row of each page.
func rowByRow[T any](pages iter.Seq2[[]T, error]) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for rows, err := range pages {
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, row := range rows {
				if !yield(row, nil) {
					return
				}
			}
		}
	}
}

// Chunk iterates over matching rows in slices of at most size using LIMIT and
// OFFSET in the query's existing order:
//
//	for emails, err := range db.Table("users").Select("email").OrderBy("id").Chunk[string](ctx, 100) {
//		// ...
//	}
//
// Chunk yields an error if the query has no ORDER BY clause or if size is less
// than 1. If the loop body modifies columns that affect which rows match, use
// [Query.ChunkByID] instead so rows are not skipped. The query's own limit and
// offset still apply.
func (q *Query) Chunk[T any](ctx context.Context, size int) iter.Seq2[[]T, error] {
	return q.ChunkFunc(ctx, size, getRows[T])
}

// ChunkFunc iterates in offset-based pages like [Query.Chunk], calling get to
// load each page's rows.
func (q *Query) ChunkFunc[T any](ctx context.Context, size int, get func(context.Context, *Query) ([]T, error)) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		switch {
		case len(q.orders) == 0:
			yield(nil, errors.New("db: Chunk needs an order, so the pages don't overlap: add OrderBy, or use ChunkByID"))
			return
		case size < 1:
			yield(nil, fmt.Errorf("db: Chunk needs a size of at least 1, but it was given %d", size))
			return
		}

		offset := q.offset
		var remaining *int
		if q.limit != nil {
			remaining = new(*q.limit)
		}
		for {
			n := size
			if remaining != nil {
				n = min(n, *remaining)
			}
			if n == 0 {
				return
			}

			rows, err := get(ctx, q.Offset(offset).Limit(n))
			if err != nil {
				yield(nil, err)
				return
			}
			if len(rows) > 0 && !yield(rows, nil) || len(rows) < n {
				return
			}
			offset += n
			if remaining != nil {
				*remaining -= n
			}
		}
	}
}

// Cursor executes the query once and streams matching rows one at a time
// scanned into T without loading the entire result set into memory:
//
//	for email, err := range db.Table("subscribers").Select("email").Cursor[string](ctx) {
//		if err != nil {
//			return err
//		}
//		// Send the newsletter...
//	}
//
// Cursor holds a database connection open until iteration ends, so keep slow
// work out of the loop. Inside a transaction, running another query while
// iterating fails with [ErrCursorOpen] because the cursor holds the
// transaction's connection.
func (q *Query) Cursor[T any](ctx context.Context) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		rows, source, err := q.query(ctx, cursorHold)
		yieldRows(rows, source, err, yield)
	}
}

// yieldRows scans each of rows into a T and yields it, until yield returns
// false. It yields err alone when the query failed.
func yieldRows[T any](rows *rows, source source, err error, yield func(T, error) bool) {
	var zero T
	if err != nil {
		yield(zero, err)
		return
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		yield(zero, err)
		return
	}
	fields, err := columnFields(reflect.TypeFor[T](), columns, source)
	if err != nil {
		yield(zero, err)
		return
	}
	for rows.Next() {
		var row T
		if err := scanRow(rows, fields, reflect.ValueOf(&row)); err != nil {
			yield(zero, err)
			return
		}
		if !yield(row, nil) {
			return
		}
	}
	if err := rows.Err(); err != nil {
		yield(zero, err)
	}
}

// keyOf returns the value of row's key column.
func keyOf(row any, key string) (any, error) {
	v := reflect.ValueOf(row)
	if v.Kind() != reflect.Struct {
		return row, nil
	}

	column := key
	if i := strings.LastIndex(column, "."); i >= 0 {
		column = column[i+1:]
	}
	for _, f := range Fields(v.Type()) {
		if f.Column == column {
			return v.FieldByIndex(f.Index).Interface(), nil
		}
	}

	return nil, fmt.Errorf("db: chunking by %s needs a field for that column, but %s has none", key, v.Type())
}
