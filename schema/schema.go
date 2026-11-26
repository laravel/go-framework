// Package schema creates, alters, drops, and inspects database tables using the
// connection carried by a context. Inside a migration, that connection is the
// migration's transaction:
//
//	func createFlightsTable(ctx context.Context) error {
//		return schema.Create(ctx, "flights", func(table *schema.Blueprint) {
//			table.ID()
//			table.String("name")
//			table.Timestamps()
//		})
//	}
//
// Each function delegates to the method of the same name on [db.SchemaBuilder]
// for the connection that [db.From] returns, including [Create], [Alter], and
// [Drop], and panics if ctx carries neither an application nor a database
// connection. Code that holds a [*db.DB] directly can call [db.DB.Schema]
// instead.
package schema

import (
	"context"

	"go.laravel.com/db"
)

// Blueprint describes a table's columns, indexes, and foreign keys for [Create]
// and [Alter].
type Blueprint = db.Blueprint

// Lock specifies the strongest table lock that MySQL and MariaDB may take while
// a schema change runs, so large tables can stay available during migrations.
// Other databases ignore it:
//
//	table.Index("coupon").Lock(schema.LockNone)
type Lock = db.TableLock

const (
	// LockNone allows concurrent reads and writes while the schema change runs.
	LockNone = db.LockNone
	// LockShared allows concurrent reads while blocking writes.
	LockShared = db.LockShared
	// LockExclusive blocks both reads and writes until the change completes.
	LockExclusive = db.LockExclusive
)

// Create creates a new table using the columns, indexes, and foreign keys added
// to the [Blueprint] inside define. It runs [db.SchemaBuilder.Create] on ctx's
// connection and returns an error if the blueprint is invalid or the database
// rejects the DDL.
func Create(ctx context.Context, table string, define func(table *Blueprint)) error {
	return db.From(ctx).Schema().Create(ctx, table, define)
}

// Alter modifies an existing table using the changes described in define. It
// runs [db.SchemaBuilder.Alter] on ctx's connection:
//
//	err := schema.Alter(ctx, "users", func(table *schema.Blueprint) {
//		table.Integer("votes").Default(0)
//		table.RenameColumn("bio", "about")
//	})
func Alter(ctx context.Context, table string, define func(table *Blueprint)) error {
	return db.From(ctx).Schema().Alter(ctx, table, define)
}

// Rename renames an existing table from its current name to to. It runs
// [db.SchemaBuilder.Rename] on ctx's connection.
func Rename(ctx context.Context, from, to string) error {
	return db.From(ctx).Schema().Rename(ctx, from, to)
}

// Drop removes a table and all of its rows. It returns an error if the table
// does not exist.
func Drop(ctx context.Context, table string) error {
	return db.From(ctx).Schema().Drop(ctx, table)
}

// DropIfExists removes a table and all of its rows if the table exists, and
// does nothing otherwise.
func DropIfExists(ctx context.Context, table string) error {
	return db.From(ctx).Schema().DropIfExists(ctx, table)
}

// DropAllTables removes every table and view in the database by running
// [db.SchemaBuilder.DropAllTables] on ctx's connection.
func DropAllTables(ctx context.Context) error {
	return db.From(ctx).Schema().DropAllTables(ctx)
}

// HasTable reports whether the named table exists in the database.
func HasTable(ctx context.Context, table string) (bool, error) {
	return db.From(ctx).Schema().HasTable(ctx, table)
}

// HasColumn reports whether the named table has the given column.
func HasColumn(ctx context.Context, table, column string) (bool, error) {
	return db.From(ctx).Schema().HasColumn(ctx, table, column)
}

// HasColumns reports whether the named table has every listed column, matching
// column names case-insensitively.
func HasColumns(ctx context.Context, table string, columns ...string) (bool, error) {
	return db.From(ctx).Schema().HasColumns(ctx, table, columns...)
}

// HasView reports whether the database has a view with the given name, matching
// case-insensitively.
func HasView(ctx context.Context, view string) (bool, error) {
	return db.From(ctx).Schema().HasView(ctx, view)
}

// HasIndex reports whether the named table has an index matching either a
// single index name or an ordered list of column names:
//
//	schema.HasIndex(ctx, "users", "users_email_unique")
//	schema.HasIndex(ctx, "users", "team_id", "created_at")
func HasIndex(ctx context.Context, table string, nameOrColumns ...string) (bool, error) {
	return db.From(ctx).Schema().HasIndex(ctx, table, nameOrColumns...)
}

// HasUnique reports whether the named table has a unique index matching either
// a single index name or an ordered list of column names, as [HasIndex] does.
func HasUnique(ctx context.Context, table string, nameOrColumns ...string) (bool, error) {
	return db.From(ctx).Schema().HasUnique(ctx, table, nameOrColumns...)
}

// Tables returns metadata for every table in the database by running
// [db.SchemaBuilder.Tables] on ctx's connection.
func Tables(ctx context.Context) ([]db.TableInfo, error) {
	return db.From(ctx).Schema().Tables(ctx)
}

// Views returns metadata for every view in the database, ordered by name.
func Views(ctx context.Context) ([]db.ViewInfo, error) {
	return db.From(ctx).Schema().Views(ctx)
}

// Types returns metadata for the user-defined types in a PostgreSQL database by
// running [db.SchemaBuilder.Types] on ctx's connection. It returns an error on
// other databases.
func Types(ctx context.Context) ([]db.TypeInfo, error) {
	return db.From(ctx).Schema().Types(ctx)
}

// Columns returns metadata for every column of table in table order.
func Columns(ctx context.Context, table string) ([]db.ColumnInfo, error) {
	return db.From(ctx).Schema().Columns(ctx, table)
}

// Indexes returns metadata for every index and primary key of table, ordered by
// name.
func Indexes(ctx context.Context, table string) ([]db.IndexInfo, error) {
	return db.From(ctx).Schema().Indexes(ctx, table)
}

// ForeignKeys returns metadata for every foreign key constraint on table.
func ForeignKeys(ctx context.Context, table string) ([]db.ForeignKeyInfo, error) {
	return db.From(ctx).Schema().ForeignKeys(ctx, table)
}

// EnsureVectorExtension installs the pgvector extension on PostgreSQL if it is
// not already present, delegating to [db.SchemaBuilder.EnsureVectorExtension].
func EnsureVectorExtension(ctx context.Context) error {
	return db.From(ctx).Schema().EnsureVectorExtension(ctx)
}

// WithoutForeignKeyConstraints runs fn inside a transaction with foreign key
// checks disabled, delegating to [db.SchemaBuilder.WithoutForeignKeyConstraints].
// The context passed to fn runs inside that transaction.
func WithoutForeignKeyConstraints(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.From(ctx).Schema().WithoutForeignKeyConstraints(ctx, fn)
}
