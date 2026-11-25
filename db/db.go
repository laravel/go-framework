// Package db runs an application's queries on PostgreSQL, MySQL, MariaDB,
// and SQLite, through [database/sql].
//
// Queries run on the connection of the context they're given: the
// application's database, or the transaction the context is in. A function
// that takes a ctx joins its caller's transaction:
//
//	err := db.Transaction(r, func(ctx context.Context) error {
//		return orders.Place(ctx, cart)
//	})
//
// Queries are built with [Table], or written with ? placeholders on every
// database:
//
//	var users []User
//	err := db.Table("users").Where("votes", ">", 100).OrderBy("name").Get(ctx, &users)
//
//	err = db.Select(ctx, &users, "select * from users where active = ?", true)
//
// A ? inside quotes is part of the string, so 'why?' stays as it is. Write ??
// for a question mark outside quotes, such as PostgreSQL's ? operator for
// jsonb columns.
//
// Times are written and read in UTC, whatever their location, and each
// connection's session uses UTC, so a column that defaults to the current
// time holds the same clock as the times an application writes.
//
// The drivers live in their own packages, db/postgres, db/mysql, and
// db/sqlite, so an application compiles only the ones it lists.
package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/laravel/go-framework/crypt"
	"github.com/laravel/go-framework/internal/querylog"
)

// A Dialect is the SQL a database speaks. The query builder writes each
// dialect's SQL.
type Dialect int

const (
	Postgres Dialect = iota + 1
	MySQL
	MariaDB
	SQLite
)

func (d Dialect) String() string {
	switch d {
	case Postgres:
		return "postgres"
	case MySQL:
		return "mysql"
	case MariaDB:
		return "mariadb"
	case SQLite:
		return "sqlite"
	}

	return fmt.Sprintf("Dialect(%d)", int(d))
}

// A Driver opens connections to one kind of database. The framework's drivers
// are postgres.Driver, mysql.Driver, and sqlite.Driver.
type Driver interface {
	// Schemes are the URL schemes the driver opens, such as postgres.
	Schemes() []string
	// Open returns a pool for the database that cfg.URL names, and the
	// dialect it speaks. Like [sql.Open], it doesn't connect.
	Open(cfg Config) (*sql.DB, Dialect, error)
	// Failure classifies an error the driver returned.
	Failure(err error) Failure
}

// A Failure is a kind of error that code may want to handle, such as a
// duplicate key.
type Failure int

const (
	// OtherFailure is every error that isn't one of the others.
	OtherFailure Failure = iota
	// UniqueViolation is a row that a unique index already has.
	UniqueViolation
	// ForeignKeyViolation is a row whose foreign key matches nothing, or a
	// delete of a row that others refer to.
	ForeignKeyViolation
	// Deadlock is a transaction the database cancelled to break a deadlock
	// or a serialization conflict. Running it again may succeed.
	Deadlock
	// LockTimeout is a statement that gave up waiting for a lock, or SQLite
	// reporting that the database is busy. Running it again may succeed.
	LockTimeout
	// MissingDatabase is a connection to a database that doesn't exist.
	MissingDatabase
	// ConnectionFailure is any other connection that couldn't open, such as
	// to a server that's down, or with a password it refused.
	ConnectionFailure
	// InvalidValue is a value that a column's type can't hold, such as
	// "abc" for a PostgreSQL uuid or date column, or a number past its
	// range.
	InvalidValue
	// CheckViolation is a row that a check constraint refuses, such as a
	// negative price where [Blueprint.Check] requires price >= 0.
	CheckViolation
	// LostConnection is a connection that broke while a query used it,
	// such as when the server restarted, or one that reached a server that
	// can no longer write, such as a primary that a failover demoted to a
	// replica. Running the query again on a new connection may succeed.
	LostConnection
)

// Config describes a connection.
type Config struct {
	// URL names the database, such as postgres://user@host/app,
	// mysql://user:secret@host/app, mariadb://user@host/app, or
	// sqlite:storage/database.sqlite. Its scheme picks the driver.
	URL string
	// BasePath is the directory that a relative SQLite path is relative
	// to. Empty means the working directory.
	BasePath string
	// MaxConnections is the most connections the pool opens at once. Zero
	// means 10.
	MaxConnections int
	// IdleTimeout is how long an unused connection stays open. Zero means
	// five minutes.
	IdleTimeout time.Duration
	// MaxLifetime is how long a connection stays open before the pool
	// replaces it, such as to spread connections across a database's
	// replicas after a failover. Zero keeps connections open while they're
	// in use.
	MaxLifetime time.Duration
	// TimePrecision is how finely the connection keeps times: a power of ten
	// from [time.Microsecond] to [time.Second]. Each time a query binds is
	// truncated to it, rather than rounded by the database, so a row
	// written now is never stored a moment in the future, and the schema
	// builder's time columns keep as many fractional digits. Zero means
	// time.Microsecond, the finest PostgreSQL and MySQL keep.
	TimePrecision time.Duration
	// Name is the connection's name, such as "reporting", which
	// [ExecutedQuery] reports to a listener. The application names its
	// connections, and its default database is "default".
	Name string
	// Logger receives each query at the debug level, with its SQL and how
	// long it took, but not its values. Nil logs nothing.
	Logger *slog.Logger
	// Listener is called after each query that runs without an error. Nil
	// calls nothing.
	Listener Listener
	// ReadHosts are read replicas, such as replica-1:5432. Selects outside a
	// transaction go to one of them at random, and every other statement
	// goes to URL's host. A replica connects with URL's credentials,
	// database, and options. Empty sends every query to URL.
	ReadHosts []string
	// Sticky sends a request's or command's reads to the writer once it
	// has written, so it reads its own writes while the replicas catch up.
	Sticky bool
	// StatementSavepoints runs each statement of a PostgreSQL transaction
	// after a savepoint, so a statement that fails leaves the transaction
	// usable, as it does on MySQL and SQLite. It costs a round trip a
	// statement. laraveltest.RefreshDatabase sets it, so a test carries on
	// after a write that fails on purpose.
	StatementSavepoints bool
}

// Apply sets the pool's limits from cfg. Drivers call it from Open.
func (cfg Config) Apply(pool *sql.DB) {
	connections := cmpOr(cfg.MaxConnections, 10)
	pool.SetMaxOpenConns(connections)
	pool.SetMaxIdleConns(connections)
	pool.SetConnMaxIdleTime(cmpOr(cfg.IdleTimeout, 5*time.Minute))
	pool.SetConnMaxLifetime(cfg.MaxLifetime)
}

// fractionalDigits returns how many fractional digits of seconds a time
// precision keeps.
func fractionalDigits(precision time.Duration) (int, error) {
	precision = cmpOr(precision, time.Microsecond)
	for digits, unit := 0, time.Second; unit >= time.Microsecond; digits, unit = digits+1, unit/10 {
		if precision == unit {
			return digits, nil
		}
	}

	return 0, fmt.Errorf("db: the time precision %v isn't a power of ten from 1µs to 1s, such as time.Millisecond", precision)
}

func cmpOr[T comparable](value, fallback T) T {
	var zero T
	if value == zero {
		return fallback
	}

	return value
}

// DB runs queries on a connection pool, or on a transaction when it came
// from [Transaction] or [DB.Begin]. A *DB is safe for concurrent use. A
// transaction runs one query at a time, so concurrent queries on it wait for
// each other, as [Concurrent] describes.
type DB struct {
	*database
	// tx is the transaction or savepoint that d runs on, or nil for the
	// pool.
	tx *transaction
}

// A database is what a pool shares with every transaction on it.
type database struct {
	pool *sql.DB
	// readers are the read replicas' pools, or none.
	readers  []*sql.DB
	sticky   bool
	dialect  Dialect
	driver   Driver
	logger   *slog.Logger
	listener Listener
	name     string
	// precision is how finely the connection keeps times, and digits is
	// how many fractional digits of seconds that is.
	precision           time.Duration
	digits              int
	statementSavepoints bool
	encrypter           *crypt.Encrypter
	morphs              []any
	// err is the error that every query fails with, for a database that
	// [Unavailable] returns.
	err error
}

// with returns a copy of d, on the same transaction, with the database
// settings that set changes.
func (d *DB) with(set func(c *database)) *DB {
	c := *d.database
	set(&c)

	return &DB{database: &c, tx: d.tx}
}

// Open returns the database that cfg.URL names, using the driver among
// drivers that opens its scheme. It doesn't connect: the first query does.
func Open(cfg Config, drivers ...Driver) (*DB, error) {
	scheme, _, ok := strings.Cut(cfg.URL, ":")
	if !ok || scheme == "" {
		return nil, fmt.Errorf("db: %q isn't a database URL, such as postgres://user@127.0.0.1/app", redact(cfg.URL))
	}
	scheme = strings.ToLower(scheme)

	digits, err := fractionalDigits(cfg.TimePrecision)
	if err != nil {
		return nil, err
	}

	var schemes []string
	for _, driver := range drivers {
		if slices.Contains(driver.Schemes(), scheme) {
			pool, dialect, err := driver.Open(cfg)
			if err != nil {
				return nil, err
			}
			readers, err := openReaders(cfg, driver)
			if err != nil {
				_ = pool.Close()
				return nil, err
			}

			return &DB{database: &database{
				pool:                pool,
				readers:             readers,
				sticky:              cfg.Sticky,
				dialect:             dialect,
				driver:              driver,
				logger:              cfg.Logger,
				listener:            cfg.Listener,
				name:                cfg.Name,
				precision:           cmpOr(cfg.TimePrecision, time.Microsecond),
				digits:              digits,
				statementSavepoints: cfg.StatementSavepoints && dialect == Postgres,
			}}, nil
		}
		schemes = append(schemes, driver.Schemes()...)
	}

	if len(drivers) == 0 {
		return nil, fmt.Errorf("db: the database URL's scheme is %s, but the application has no database drivers: add one, such as postgres.Driver, to Options.Drivers", scheme)
	}

	return nil, fmt.Errorf("db: the database URL's scheme is %s, but the application's drivers open %s: add the driver for %s to Options.Drivers", scheme, strings.Join(schemes, ", "), scheme)
}

// redact hides a URL's password.
func redact(rawURL string) string {
	at := strings.LastIndex(rawURL, "@")
	scheme := strings.Index(rawURL, "://")
	if at < 0 || scheme < 0 || at < scheme {
		return rawURL
	}
	credentials := rawURL[scheme+3 : at]
	if user, _, ok := strings.Cut(credentials, ":"); ok {
		return rawURL[:scheme+3] + user + ":xxxxx" + rawURL[at:]
	}

	return rawURL
}

// Unavailable returns a DB whose every query fails with err. An application
// without a database URL gets one, so a query explains what's missing.
func Unavailable(err error) *DB {
	return &DB{database: &database{err: err}}
}

// Close closes the pool and its read replicas' pools. Closing a
// transaction does nothing: commit it or roll it back.
func (d *DB) Close() error {
	if d.pool == nil || d.tx != nil {
		return nil
	}
	errs := []error{d.pool.Close()}
	for _, reader := range d.readers {
		errs = append(errs, reader.Close())
	}

	return errors.Join(errs...)
}

// WithEncrypter returns a copy of d that encrypts and decrypts
// [crypt.Encrypted] values with encrypter. A query binds an Encrypted value
// as its ciphertext, and decrypts a column it scans into an Encrypted field.
// The application gives its connections its encrypter this way.
func (d *DB) WithEncrypter(encrypter *crypt.Encrypter) *DB {
	return d.with(func(c *database) { c.encrypter = encrypter })
}

// Morphs returns the models that the type columns of d's polymorphic
// relationships may name, which [DB.WithMorphs] sets. The model package
// reads them to find the model a type column names.
func (d *DB) Morphs() []any {
	return d.morphs
}

// WithMorphs returns a copy of d whose polymorphic relationships may refer
// to models, such as models.Post{}. The application gives its databases
// laravel.Options.Morphs this way.
func (d *DB) WithMorphs(models ...any) *DB {
	return d.with(func(c *database) { c.morphs = models })
}

// Dialect returns the SQL the database speaks.
func (d *DB) Dialect() Dialect {
	return d.dialect
}

// TimePrecision returns how finely the database keeps times, its
// [Config.TimePrecision]. Queries truncate the times they write to it.
func (d *DB) TimePrecision() time.Duration {
	return d.precision
}

// Pool returns the underlying pool, for a library that needs a *sql.DB, or
// nil when the database is [Unavailable]. It's the writer's pool. Its
// queries don't join a transaction this DB is on.
func (d *DB) Pool() *sql.DB {
	return d.pool
}

// InTransaction reports whether d is a transaction.
func (d *DB) InTransaction() bool {
	return d.tx != nil
}

// Exec runs a statement and returns its result.
func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	query, args, err := expand(query, args)
	if err != nil {
		return nil, err
	}

	return d.ExecContext(ctx, d.rebind(query), args...)
}

// Select runs a query and scans its rows into dst, which points to a slice
// of structs or of single values:
//
//	var titles []string
//	err := conn.Select(ctx, &titles, "select title from posts where user_id = ?", id)
func (d *DB) Select(ctx context.Context, dst any, query string, args ...any) error {
	query, args, err := expand(query, args)
	if err != nil {
		return err
	}
	rows, err := d.rows(ctx, statementHold, d.rebind(query), args...)
	if err != nil {
		return err
	}

	return scanAll(rows, dst, source{})
}

// SelectOne scans the first row into dst, which points to a struct or a
// single value. No row is a [*NotFoundError], which responds with a 404.
func (d *DB) SelectOne(ctx context.Context, dst any, query string, args ...any) error {
	query, args, err := expand(query, args)
	if err != nil {
		return err
	}
	rows, err := d.rows(ctx, statementHold, d.rebind(query), args...)
	if err != nil {
		return err
	}

	return scanOne(rows, dst, source{})
}

// SelectSets runs a query that returns several result sets, such as a
// call of a stored procedure, and scans each set's rows into the slice
// that the element of dsts in its place points to:
//
//	var users []User
//	var orders []Order
//	err := conn.SelectSets(ctx, []any{&users, &orders}, "call customer_summary(?)", id)
//
// MySQL's and MariaDB's procedures return several sets. A query that
// returns fewer sets than dsts is an error, and the sets after them are
// left unread.
func (d *DB) SelectSets(ctx context.Context, dsts []any, query string, args ...any) error {
	query, args, err := expand(query, args)
	if err != nil {
		return err
	}
	rows, err := d.rows(ctx, statementHold, d.rebind(query), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for i, dst := range dsts {
		if i > 0 && !rows.NextResultSet() {
			if err := rows.Err(); err != nil {
				return err
			}
			return fmt.Errorf("db: the query returned %d result sets, but SelectSets was given %d slices to scan them into", i, len(dsts))
		}
		if err := scanSet(rows, dst, source{}); err != nil {
			return err
		}
	}

	return nil
}

// The four methods below are database/sql's own. They pass the query to the
// driver as written, without rewriting ? placeholders, so a *DB serves
// libraries that take these methods, such as code that sqlc generates.

// ExecContext runs a statement as written.
func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := d.usable(); err != nil {
		return nil, err
	}
	args, err := d.bound(ctx, args)
	if err != nil {
		return nil, err
	}
	if d.tx == nil {
		start := time.Now()
		d.wrote(ctx)
		result, err := d.pool.ExecContext(ctx, query, args...)
		return result, d.finish(ctx, query, start, err)
	}

	release, err := d.hold(ctx, statementHold)
	if err != nil {
		return nil, err
	}

	return d.execHeld(ctx, release, query, args...)
}

// execHeld runs a statement on the transaction, whose level the caller
// holds, lets go of the level, and then finishes the statement.
func (d *DB) execHeld(ctx context.Context, release func(), query string, args ...any) (sql.Result, error) {
	start := time.Now()
	d.guard(ctx)
	result, err := d.tx.ExecContext(ctx, query, args...)
	release()

	return result, d.finish(ctx, query, start, err)
}

// hold takes the transaction's level as kind, and fails as a query does when
// the transaction has ended while it waited.
func (d *DB) hold(ctx context.Context, kind holdKind) (func(), error) {
	release, err := d.tx.level.take(ctx, kind)
	if err != nil {
		return nil, err
	}
	if err := d.usable(); err != nil {
		release()
		return nil, err
	}

	return release, nil
}

// QueryContext runs a query as written. In a transaction, it reads every
// row before it returns, as the transaction's connection runs one query at
// a time, so stream a large result with [Cursor] instead.
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if d.tx == nil {
		rows, _, err := d.query(ctx, statementHold, query, args...)
		return rows, err
	}

	rows, err := d.rows(ctx, statementHold, query, args...)
	if err != nil {
		return nil, err
	}
	replayed, err := read(rows, false)
	if err != nil {
		return nil, err
	}

	return replayed.rows(ctx)
}

// query runs a query as written. In a transaction, it holds the level as
// kind and returns the function that lets go of it, once the rows are read.
func (d *DB) query(ctx context.Context, kind holdKind, query string, args ...any) (*sql.Rows, func(), error) {
	if err := d.usable(); err != nil {
		return nil, nil, err
	}
	args, err := d.bound(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	if d.tx == nil {
		start := time.Now()
		rows, err := d.reader(ctx, query).QueryContext(ctx, query, args...)
		return rows, nil, d.finish(ctx, query, start, err)
	}

	release, err := d.hold(ctx, kind)
	if err != nil {
		return nil, nil, err
	}
	start := time.Now()
	d.guard(ctx)
	rows, err := d.tx.QueryContext(ctx, query, args...)
	if err != nil {
		release()
		return nil, nil, d.finish(ctx, query, start, err)
	}

	return rows, release, d.finish(ctx, query, start, nil)
}

// rows runs a query as written, as QueryContext does, holding a
// transaction's level as kind until the rows close. An error that the
// database reports while the rows are read, such as MySQL's for a row that
// NoWait found locked, is a [*QueryError] too, so FailureOf classifies it.
func (d *DB) rows(ctx context.Context, kind holdKind, query string, args ...any) (*rows, error) {
	sqlRows, release, err := d.query(ctx, kind, query, args...)
	if err != nil {
		return nil, err
	}

	return &rows{Rows: sqlRows, db: d, sql: query, release: release}, nil
}

type rows struct {
	*sql.Rows
	db      *DB
	sql     string
	release func()
}

func (r *rows) Err() error {
	return r.db.wrap(r.sql, r.Rows.Err())
}

func (r *rows) Close() error {
	err := r.Rows.Close()
	if r.release != nil {
		r.release()
	}

	return err
}

// QueryRowContext runs a query that returns at most one row, as written.
// The row's Scan returns any error.
func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if d.tx != nil {
		rows, err := d.rows(ctx, statementHold, query, args...)
		if err != nil {
			return replay{err: err}.row(ctx)
		}
		replayed, err := read(rows, true)
		if err != nil {
			return replay{err: err}.row(ctx)
		}
		return replayed.row(ctx)
	}

	args, err := d.bound(ctx, args)
	if unusable := d.usable(); unusable != nil || err != nil {
		return replay{err: cmp.Or(unusable, err)}.row(ctx)
	}
	start := time.Now()
	defer func() { _ = d.finish(ctx, query, start, nil) }()

	return d.reader(ctx, query).QueryRowContext(ctx, query, args...)
}

// PrepareContext prepares a statement as written. In a transaction, the
// statement's queries take turns with the transaction's other work, as
// [Concurrent] describes, and read every row before they return, as
// [DB.QueryContext] does. The statement lasts until the transaction ends.
func (d *DB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := d.usable(); err != nil {
		return nil, err
	}
	if d.tx != nil {
		pool, err := d.tx.statements.open(d)
		if err != nil {
			return nil, err
		}
		return pool.PrepareContext(ctx, query)
	}
	d.wrote(ctx)

	return d.pool.PrepareContext(ctx, query)
}

// finish logs, traces, and listens to a query, and wraps its error.
func (d *DB) finish(ctx context.Context, query string, start time.Time, err error) error {
	d.trace(ctx, query, start, err)
	if err == nil {
		d.listen(ctx, query, start)
	}
	if d.logger != nil && !querylog.IsQuiet(ctx) && d.logger.Enabled(ctx, slog.LevelDebug) {
		elapsed := float64(time.Since(start).Microseconds()) / 1000
		d.logger.DebugContext(ctx, "query", "sql", query, "duration_ms", elapsed, "dialect", d.dialect.String())
	}

	return d.wrap(query, err)
}

// wrap returns err as a [*QueryError] with its failure classified.
func (d *DB) wrap(query string, err error) error {
	if err == nil {
		return nil
	}

	failure := OtherFailure
	if d.driver != nil {
		failure = d.driver.Failure(err)
	}

	return &QueryError{SQL: query, Err: err, Failure: failure}
}

// QueryError is a query that failed. Its message has the SQL, without the
// values bound to it, unless the query failed connecting, before the SQL
// reached the database.
type QueryError struct {
	SQL     string
	Err     error
	Failure Failure
}

func (e *QueryError) Error() string {
	if e.Failure == ConnectionFailure || e.Failure == MissingDatabase {
		return e.Err.Error()
	}

	return fmt.Sprintf("%v (SQL: %s)", e.Err, e.SQL)
}

func (e *QueryError) Unwrap() error {
	return e.Err
}

// FailureOf returns the kind of failure err is, or OtherFailure when it
// isn't a query's error.
func FailureOf(err error) Failure {
	if queryErr, ok := errors.AsType[*QueryError](err); ok {
		return queryErr.Failure
	}

	return OtherFailure
}

// IsUniqueViolation reports whether err is a write that a unique index
// refused, such as a second account with one email address.
func IsUniqueViolation(err error) bool {
	return FailureOf(err) == UniqueViolation
}

// NotFoundError is the error for a query that found no row. It responds with
// a 404, which says "Not Found" outside debug mode, and errors.Is matches
// it with [sql.ErrNoRows].
type NotFoundError struct {
	// Table is the table the query read, or "".
	Table string
}

func (e *NotFoundError) Error() string {
	if e.Table == "" {
		return "db: no row matched the query"
	}

	return "db: no row in " + e.Table + " matched the query"
}

// StatusCode returns 404.
func (e *NotFoundError) StatusCode() int { return 404 }

// Is reports whether target is sql.ErrNoRows.
func (e *NotFoundError) Is(target error) bool { return target == sql.ErrNoRows }

// MultipleRowsError is the error for a query that expected one row and
// found several.
type MultipleRowsError struct {
	Table string
}

func (e *MultipleRowsError) Error() string {
	return "db: more than one row in " + e.Table + " matched a query that expected one"
}
