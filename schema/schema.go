// Package schema creates, changes, and inspects the tables of the database
// that a context's queries run on. In a migration, that's the migration's
// transaction:
//
//	func createFlightsTable(ctx context.Context) error {
//		return schema.Create(ctx, "flights", func(table *schema.Blueprint) {
//			table.ID()
//			table.String("name")
//			table.Timestamps()
//		})
//	}
//
// Each function runs on the connection that [db.From] returns for ctx, as
// the method of the same name on [db.SchemaBuilder] does. Code that holds a
// *db.DB uses its Schema method instead.
package schema

import (
	"context"

	"go.laravel.com/db"
)

// A Blueprint describes a table's columns, indexes, and foreign keys, for
// [Create] and [Alter].
type Blueprint = db.Blueprint

// A Lock is the strongest lock that MySQL and MariaDB may take on a table
// while a migration changes it, for a large table that must stay
// available. Other databases ignore it:
//
//	table.Index("coupon").Lock(schema.LockNone)
type Lock = db.TableLock

const (
	// LockNone lets reads and writes go on during the change.
	LockNone = db.LockNone
	// LockShared lets reads go on while writes wait.
	LockShared = db.LockShared
	// LockExclusive makes reads and writes wait.
	LockExclusive = db.LockExclusive
)

// Create creates a table with the columns, indexes, and foreign keys that
// define adds to its blueprint, as [db.SchemaBuilder.Create] does.
func Create(ctx context.Context, table string, define func(table *Blueprint)) error {
	return db.From(ctx).Schema().Create(ctx, table, define)
}

// Alter changes a table, as [db.SchemaBuilder.Alter] does:
//
//	err := schema.Alter(ctx, "users", func(table *schema.Blueprint) {
//		table.Integer("votes").Default(0)
//		table.RenameColumn("bio", "about")
//	})
func Alter(ctx context.Context, table string, define func(table *Blueprint)) error {
	return db.From(ctx).Schema().Alter(ctx, table, define)
}

// Rename gives a table a new name, as [db.SchemaBuilder.Rename] does.
func Rename(ctx context.Context, from, to string) error {
	return db.From(ctx).Schema().Rename(ctx, from, to)
}

// Drop drops a table and its rows. It fails when the table doesn't exist.
func Drop(ctx context.Context, table string) error {
	return db.From(ctx).Schema().Drop(ctx, table)
}

// DropIfExists drops a table and its rows, if the table exists.
func DropIfExists(ctx context.Context, table string) error {
	return db.From(ctx).Schema().DropIfExists(ctx, table)
}

// DropAllTables drops every table and view in the database, as
// [db.SchemaBuilder.DropAllTables] does.
func DropAllTables(ctx context.Context) error {
	return db.From(ctx).Schema().DropAllTables(ctx)
}

// HasTable reports whether the table exists.
func HasTable(ctx context.Context, table string) (bool, error) {
	return db.From(ctx).Schema().HasTable(ctx, table)
}

// HasColumn reports whether the table has the column.
func HasColumn(ctx context.Context, table, column string) (bool, error) {
	return db.From(ctx).Schema().HasColumn(ctx, table, column)
}

// HasColumns reports whether the table has every one of the columns.
func HasColumns(ctx context.Context, table string, columns ...string) (bool, error) {
	return db.From(ctx).Schema().HasColumns(ctx, table, columns...)
}

// HasView reports whether the database has the view.
func HasView(ctx context.Context, view string) (bool, error) {
	return db.From(ctx).Schema().HasView(ctx, view)
}

// HasIndex reports whether the table has an index with the name, or on the
// columns in order:
//
//	schema.HasIndex(ctx, "users", "users_email_unique")
//	schema.HasIndex(ctx, "users", "team_id", "created_at")
func HasIndex(ctx context.Context, table string, nameOrColumns ...string) (bool, error) {
	return db.From(ctx).Schema().HasIndex(ctx, table, nameOrColumns...)
}

// HasUnique reports whether the table has a unique index with the name, or
// on the columns in order, as [HasIndex] does.
func HasUnique(ctx context.Context, table string, nameOrColumns ...string) (bool, error) {
	return db.From(ctx).Schema().HasUnique(ctx, table, nameOrColumns...)
}

// Tables returns the database's tables, as [db.SchemaBuilder.Tables] does.
func Tables(ctx context.Context) ([]db.TableInfo, error) {
	return db.From(ctx).Schema().Tables(ctx)
}

// Views returns the database's views, by name.
func Views(ctx context.Context) ([]db.ViewInfo, error) {
	return db.From(ctx).Schema().Views(ctx)
}

// Types returns the user-defined types of a PostgreSQL database, as
// [db.SchemaBuilder.Types] does.
func Types(ctx context.Context) ([]db.TypeInfo, error) {
	return db.From(ctx).Schema().Types(ctx)
}

// Columns returns the table's columns, in the table's order.
func Columns(ctx context.Context, table string) ([]db.ColumnInfo, error) {
	return db.From(ctx).Schema().Columns(ctx, table)
}

// Indexes returns the table's indexes and its primary key, by name.
func Indexes(ctx context.Context, table string) ([]db.IndexInfo, error) {
	return db.From(ctx).Schema().Indexes(ctx, table)
}

// ForeignKeys returns the table's foreign keys.
func ForeignKeys(ctx context.Context, table string) ([]db.ForeignKeyInfo, error) {
	return db.From(ctx).Schema().ForeignKeys(ctx, table)
}

// EnsureVectorExtension installs the pgvector extension on PostgreSQL if
// the database doesn't have it, as [db.SchemaBuilder.EnsureVectorExtension]
// does.
func EnsureVectorExtension(ctx context.Context) error {
	return db.From(ctx).Schema().EnsureVectorExtension(ctx)
}

// WithoutForeignKeyConstraints runs fn with the database's foreign key
// checks off, as [db.SchemaBuilder.WithoutForeignKeyConstraints] does. fn's
// ctx is in a transaction.
func WithoutForeignKeyConstraints(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.From(ctx).Schema().WithoutForeignKeyConstraints(ctx, fn)
}
