// Package sqlite is Laravel's SQLite driver, built on modernc.org/sqlite,
// which is pure Go and needs no C compiler. List it in an application's
// options to connect to sqlite: URLs:
//
//	laravel.Options{
//		Drivers: []db.Driver{sqlite.Driver},
//	}
//
// sqlite:storage/database.sqlite is relative to the application's base
// path, sqlite:///var/data/app.sqlite is absolute, and sqlite::memory: is a
// database in memory that lasts as long as the pool. An in-memory database's
// pool has one connection, so while a transaction holds it, a query outside
// the transaction waits until its context ends.
package sqlite

import (
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"

	"go.laravel.com/db"
)

// Driver opens SQLite databases.
var Driver db.Driver = driver{}

type driver struct{}

func (driver) Schemes() []string {
	return []string{"sqlite"}
}

// Open creates the database file when it doesn't exist, but not its
// directory. Connections enforce foreign keys, wait up to five seconds for
// a lock, and start transactions that write with a write lock, so two
// transactions don't deadlock upgrading their locks. Times are written in
// UTC, since SQLite compares them as text.
func (driver) Open(cfg db.Config) (*sql.DB, db.Dialect, error) {
	rest := strings.TrimPrefix(cfg.URL[len("sqlite:"):], "//")
	path, query, _ := strings.Cut(rest, "?")

	params, err := url.ParseQuery(query)
	if err != nil {
		return nil, 0, err
	}
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", "busy_timeout(5000)")
	params.Set("_time_format", "sqlite")
	params.Set("_timezone", "UTC")
	params.Set("_txlock", "immediate")

	memory := path == ":memory:"
	if !memory {
		params.Add("_pragma", "journal_mode(wal)")
	}
	if !memory && !filepath.IsAbs(path) && cfg.BasePath != "" {
		path = filepath.Join(cfg.BasePath, path)
	}

	pool, err := sql.Open("sqlite", path+"?"+params.Encode())
	if err != nil {
		return nil, 0, err
	}
	cfg.Apply(pool)
	if memory {
		// Each connection to :memory: is a database of its own, so the pool
		// keeps one connection open for as long as it lives.
		pool.SetMaxOpenConns(1)
		pool.SetMaxIdleConns(1)
		pool.SetConnMaxIdleTime(0)
	}

	return pool, db.SQLite, nil
}

func (driver) Failure(err error) db.Failure {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return db.OtherFailure
	}

	switch sqliteErr.Code() {
	case 2067, 1555: // SQLITE_CONSTRAINT_UNIQUE, SQLITE_CONSTRAINT_PRIMARYKEY
		return db.UniqueViolation
	case 787: // SQLITE_CONSTRAINT_FOREIGNKEY
		return db.ForeignKeyViolation
	case 275: // SQLITE_CONSTRAINT_CHECK
		return db.CheckViolation
	case 5, 6, 517: // SQLITE_BUSY, SQLITE_LOCKED, SQLITE_BUSY_SNAPSHOT
		return db.LockTimeout
	}
	if sqliteErr.Code()&0xff == 14 { // SQLITE_CANTOPEN and its extended codes
		return db.ConnectionFailure
	}

	return db.OtherFailure
}
