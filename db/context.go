package db

import (
	"context"
	"database/sql"
	"iter"

	"go.laravel.com/internal/scope"
)

// connectionKey is the context key of the connection or transaction that a
// context's queries run on, in place of the application's database.
type connectionKey struct{}

// application is what package db reads from the application that a
// context carries.
type application interface {
	DB() *DB
	Connection(name string) *DB
}

// From returns the connection that ctx's queries run on: the transaction
// ctx is in, the connection that [Connection] chose, or the application's
// database. It's for code that needs the *DB itself, such as a library
// that takes database/sql's methods, or the schema builder:
//
//	post, err := queries.New(db.From(ctx)).FindPost(ctx, id)
//
// It panics when ctx carries neither the application nor a connection,
// such as context.Background().
func From(ctx context.Context) *DB {
	return connection(ctx, "db.From")
}

// connection returns the connection that ctx's queries run on. function
// names the exported function that needed it, for the panic.
func connection(ctx context.Context, function string) *DB {
	if conn := inside(ctx); conn != nil {
		return conn
	}

	return scope.Get[application](ctx, function).DB()
}

// inside returns the connection that [DB.Context] gave ctx, or nil.
func inside(ctx context.Context) *DB {
	conn, _ := ctx.Value(connectionKey{}).(*DB)

	return conn
}

// InTransaction reports whether ctx's queries run in a transaction, as
// they do inside [Transaction].
func InTransaction(ctx context.Context) bool {
	conn := inside(ctx)

	return conn != nil && conn.InTransaction()
}

// Context returns a copy of ctx whose queries run on d, for code that holds
// a *DB, such as one from [Open], rather than an application's context:
//
//	ctx = conn.Context(ctx)
//	user, err := model.Find[User](ctx, 42)
//
// [Transaction] gives its function a context like this for the
// transaction.
func (d *DB) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, connectionKey{}, d)
}

// Within returns the transaction that ctx is in, when it began on d, and
// otherwise d. A store that holds a connection, such as a cache's, runs
// its queries on Within(ctx), so its writes commit and roll back with its
// caller's transaction, rather than wait for the transaction's locks:
//
//	err := db.Table("cache").On(s.conn.Within(ctx)).Insert(ctx, values)
func (d *DB) Within(ctx context.Context) *DB {
	conn := inside(ctx)
	if conn == nil || conn.tx == nil {
		return d
	}
	began := conn.tx.outside
	if began == nil {
		began = conn
	}
	if began != d {
		return d
	}

	return conn
}

// Connection returns a copy of ctx whose queries run on the application's
// database connection named name, one of the connections in
// config.Database.Connections:
//
//	reporting := db.Connection(r, "reporting")
//	err := db.Table("sales").GroupBy("region").Get(reporting, &totals)
//
// Models, [Transaction], and [From] use it the same way. It panics when the
// application has no connection named name.
func Connection(ctx context.Context, name string) context.Context {
	return scope.Get[application](ctx, "db.Connection").Connection(name).Context(ctx)
}

// Outside returns a copy of ctx whose queries run outside the transaction
// ctx is in, on the connection the transaction began on, for a write that
// must stay when the transaction rolls back, such as an audit log:
//
//	err := db.Transaction(r, func(ctx context.Context) error {
//		if err := model.Create(db.Outside(ctx), &models.Attempt{UserID: user.ID}); err != nil {
//			return err
//		}
//		// ...
//	})
//
// SQLite has one writer at a time, and a transaction holds the write lock
// from the moment it begins, so on SQLite a write outside a transaction
// waits for the transaction to end. From inside the transaction's function,
// such a write fails with a [LockTimeout] after five seconds.
//
// Outside a transaction, it returns ctx. Background work, the functions
// that [AfterCommit] holds, and dispatched jobs run outside their caller's
// transaction this way.
func Outside(ctx context.Context) context.Context {
	conn := inside(ctx)
	if conn == nil || conn.tx == nil || conn.tx.outside == nil {
		return ctx
	}

	return conn.tx.outside.Context(ctx)
}

// Exec runs a statement on ctx's connection, as [From] finds it, and
// returns its result. Write a ? for each value:
//
//	_, err := db.Exec(ctx, "update orders set status = 'shipped' where id = ?", id)
func Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return connection(ctx, "db.Exec").Exec(ctx, query, args...)
}

// Select runs a query on ctx's connection, as [From] finds it, and scans
// its rows into dst, which points to a slice of structs or of single
// values:
//
//	var titles []string
//	err := db.Select(ctx, &titles, "select title from posts where user_id = ?", id)
func Select(ctx context.Context, dst any, query string, args ...any) error {
	return connection(ctx, "db.Select").Select(ctx, dst, query, args...)
}

// SelectOne runs a query on ctx's connection, as [From] finds it, and
// scans the first row into dst, which points to a struct or a single value.
// No row is a [*NotFoundError], which responds with a 404.
func SelectOne(ctx context.Context, dst any, query string, args ...any) error {
	return connection(ctx, "db.SelectOne").SelectOne(ctx, dst, query, args...)
}

// SelectSets runs a query that returns several result sets on ctx's
// connection, as [From] finds it, and scans each set into the slice that
// the element of dsts in its place points to, as [DB.SelectSets] does.
func SelectSets(ctx context.Context, dsts []any, query string, args ...any) error {
	return connection(ctx, "db.SelectSets").SelectSets(ctx, dsts, query, args...)
}

// Cursor runs a query on ctx's connection, as [From] finds it, and yields
// its rows one at a time as the database sends them, each scanned into T as
// [Select] scans a row, so a large result never sits in memory at once:
//
//	for subscriber, err := range db.Cursor[Subscriber](ctx, "select id, email from subscribers order by id") {
//		if err != nil {
//			return err
//		}
//		// Send the newsletter...
//	}
//
// It holds a connection until the loop ends, so keep slow work out of the
// loop. Inside a transaction, a query inside the loop fails with
// [ErrCursorOpen], since the rows hold the transaction's connection.
func Cursor[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error] {
	conn := connection(ctx, "db.Cursor")

	return func(yield func(T, error) bool) {
		query, args, err := expand(query, args)
		if err != nil {
			var zero T
			yield(zero, err)
			return
		}
		rows, err := conn.rows(ctx, cursorHold, conn.rebind(query), args...)
		yieldRows(rows, source{}, err, yield)
	}
}

// Table starts a query on the table name, such as "users", or "users as u"
// with an alias. The query runs on the connection of the ctx that runs it,
// as [From] finds it:
//
//	var users []User
//	err := db.Table("users").Where("votes", ">", 100).OrderBy("name").Get(ctx, &users)
//
// [Query.On] runs it on a *DB of your own instead.
func Table(name string) *Query {
	return &Query{table: name}
}
