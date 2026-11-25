package db

import (
	"fmt"
	"strings"

	"go.laravel.com/str"
)

// A Blueprint describes a table that [SchemaBuilder.Create] creates or the changes
// that [SchemaBuilder.Alter] makes to one. Its methods add columns, indexes, and
// foreign keys, and Alter's drop and rename methods change what the table
// already has:
//
//	err := conn.Schema().Create(ctx, "posts", func(table *db.Blueprint) {
//		table.ID()
//		table.ForeignID("user_id").Constrained().CascadeOnDelete()
//		table.String("title")
//		table.Text("body").Nullable()
//		table.Timestamps()
//	})
//
// Columns are not null unless they're [Column.Nullable].
type Blueprint struct {
	table    string
	dialect  Dialect
	creating bool
	commands []*schemaCommand
	// timePrecision is the fractional digits of seconds that the
	// connection's time columns keep unless a column says otherwise.
	timePrecision int

	temporary                  bool
	engine, charset, collation string
	comment                    *string

	err error
}

// A schemaCommand is one change a blueprint makes, in the order it was
// described. Each kind uses the fields it needs.
type schemaCommand struct {
	kind    commandKind
	column  *Column
	index   *Index
	foreign *ForeignKey
	// columns are the columns dropColumn drops.
	columns []string
	// name is the index, foreign key, or check a drop names, a new check's
	// name, or what a rename renames, and to is its new name.
	name, to string
	// condition is a new check's SQL.
	condition string
	// instant and lock are how MySQL and MariaDB may drop columns, as
	// [DroppedColumns] sets them.
	instant bool
	lock    TableLock
}

type commandKind int

const (
	addColumn commandKind = iota
	changeColumn
	renameColumn
	dropColumn
	addIndex
	addForeign
	dropPrimary
	dropIndex
	dropForeign
	renameIndex
	tableComment
	addCheck
	dropCheck
)

func (b *Blueprint) add(command *schemaCommand) {
	b.commands = append(b.commands, command)
}

func (b *Blueprint) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

// Temporary makes the table one that only this database session sees, and
// that the database drops when the session ends.
func (b *Blueprint) Temporary() {
	b.temporary = true
}

// Engine sets the table's storage engine on MySQL and MariaDB, such as
// InnoDB.
func (b *Blueprint) Engine(engine string) {
	b.engine = engine
}

// Charset sets the table's default character set on MySQL and MariaDB.
func (b *Blueprint) Charset(charset string) {
	b.charset = charset
}

// Collation sets the table's default collation on MySQL and MariaDB.
func (b *Blueprint) Collation(collation string) {
	b.collation = collation
}

// Comment adds a comment on the table, on PostgreSQL, MySQL, and MariaDB.
func (b *Blueprint) Comment(comment string) {
	b.comment = &comment
	if !b.creating {
		b.add(&schemaCommand{kind: tableComment})
	}
}

// Column types.

func (b *Blueprint) column(kind columnKind, name string) *Column {
	c := &Column{blueprint: b, kind: kind, name: name}
	switch kind {
	case timeColumn, timeTZColumn, dateTimeColumn, dateTimeTZColumn, timestampColumn, timestampTZColumn:
		c.precision = b.timePrecision
	}
	b.add(&schemaCommand{kind: addColumn, column: c})

	return c
}

// ID adds an auto-incrementing big integer primary key named id.
func (b *Blueprint) ID() *Column {
	return b.BigIncrements("id")
}

// Increments adds an auto-incrementing integer primary key.
func (b *Blueprint) Increments(name string) *Column {
	return b.Integer(name).Unsigned().AutoIncrement()
}

// BigIncrements adds an auto-incrementing big integer primary key.
func (b *Blueprint) BigIncrements(name string) *Column {
	return b.BigInteger(name).Unsigned().AutoIncrement()
}

// MediumIncrements adds an auto-incrementing medium integer primary key.
func (b *Blueprint) MediumIncrements(name string) *Column {
	return b.MediumInteger(name).Unsigned().AutoIncrement()
}

// SmallIncrements adds an auto-incrementing small integer primary key.
func (b *Blueprint) SmallIncrements(name string) *Column {
	return b.SmallInteger(name).Unsigned().AutoIncrement()
}

// TinyIncrements adds an auto-incrementing tiny integer primary key.
func (b *Blueprint) TinyIncrements(name string) *Column {
	return b.TinyInteger(name).Unsigned().AutoIncrement()
}

// Integer adds a 4-byte integer column.
func (b *Blueprint) Integer(name string) *Column { return b.column(integerColumn, name) }

// BigInteger adds an 8-byte integer column.
func (b *Blueprint) BigInteger(name string) *Column { return b.column(bigIntegerColumn, name) }

// MediumInteger adds a 3-byte integer column on MySQL and MariaDB, and a
// 4-byte one elsewhere.
func (b *Blueprint) MediumInteger(name string) *Column { return b.column(mediumIntegerColumn, name) }

// SmallInteger adds a 2-byte integer column.
func (b *Blueprint) SmallInteger(name string) *Column { return b.column(smallIntegerColumn, name) }

// TinyInteger adds a 1-byte integer column on MySQL and MariaDB, and a
// 2-byte one elsewhere.
func (b *Blueprint) TinyInteger(name string) *Column { return b.column(tinyIntegerColumn, name) }

// Float adds a floating-point column with 53 bits of precision. Set others
// with [Column.Precision].
func (b *Blueprint) Float(name string) *Column {
	c := b.column(floatColumn, name)
	c.precision = 53

	return c
}

// Double adds a double-precision floating-point column.
func (b *Blueprint) Double(name string) *Column { return b.column(doubleColumn, name) }

// Decimal adds an exact decimal column with total digits, places of them
// after the decimal point.
func (b *Blueprint) Decimal(name string, total, places int) *Column {
	c := b.column(decimalColumn, name)
	c.total, c.places = total, places

	return c
}

// Boolean adds a boolean column.
func (b *Blueprint) Boolean(name string) *Column { return b.column(booleanColumn, name) }

// Char adds a fixed-length text column of 255 characters. Set another
// length with [Column.Length].
func (b *Blueprint) Char(name string) *Column {
	c := b.column(charColumn, name)
	c.length = 255

	return c
}

// String adds a text column of up to 255 characters. Set another length
// with [Column.Length].
func (b *Blueprint) String(name string) *Column {
	c := b.column(stringColumn, name)
	c.length = 255

	return c
}

// TinyText adds a text column of up to 255 bytes.
func (b *Blueprint) TinyText(name string) *Column { return b.column(tinyTextColumn, name) }

// Text adds a text column. Only MySQL and MariaDB limit its size, to 64 KB.
func (b *Blueprint) Text(name string) *Column { return b.column(textColumn, name) }

// MediumText adds a text column of up to 16 MB on MySQL and MariaDB.
func (b *Blueprint) MediumText(name string) *Column { return b.column(mediumTextColumn, name) }

// LongText adds a text column of up to 4 GB on MySQL and MariaDB.
func (b *Blueprint) LongText(name string) *Column { return b.column(longTextColumn, name) }

// Enum adds a text column that must hold one of values.
func (b *Blueprint) Enum(name string, values ...string) *Column {
	if len(values) == 0 {
		b.fail(fmt.Errorf("db: the enum column `%s` needs at least one value", name))
	}
	c := b.column(enumColumn, name)
	c.values = values

	return c
}

// JSON adds a JSON column, which is text on SQLite.
func (b *Blueprint) JSON(name string) *Column { return b.column(jsonColumn, name) }

// JSONB adds a jsonb column on PostgreSQL, and a JSON column elsewhere.
func (b *Blueprint) JSONB(name string) *Column { return b.column(jsonbColumn, name) }

// Date adds a date column.
func (b *Blueprint) Date(name string) *Column { return b.column(dateColumn, name) }

// Time adds a time of day column.
func (b *Blueprint) Time(name string) *Column { return b.column(timeColumn, name) }

// TimeTZ adds a time of day column, which keeps its time zone on
// PostgreSQL.
func (b *Blueprint) TimeTZ(name string) *Column { return b.column(timeTZColumn, name) }

// DateTime adds a date and time column.
func (b *Blueprint) DateTime(name string) *Column { return b.column(dateTimeColumn, name) }

// DateTimeTZ adds a date and time column, which keeps its time zone on
// PostgreSQL.
func (b *Blueprint) DateTimeTZ(name string) *Column { return b.column(dateTimeTZColumn, name) }

// Timestamp adds a timestamp column. It keeps the fractional seconds of the
// connection's [Config.TimePrecision], microseconds unless the connection
// says otherwise, or those of [Column.Precision].
func (b *Blueprint) Timestamp(name string) *Column { return b.column(timestampColumn, name) }

// TimestampTZ adds a timestamp column, which keeps its time zone on
// PostgreSQL.
func (b *Blueprint) TimestampTZ(name string) *Column { return b.column(timestampTZColumn, name) }

// Year adds a year column.
func (b *Blueprint) Year(name string) *Column { return b.column(yearColumn, name) }

// Binary adds a column for binary data.
func (b *Blueprint) Binary(name string) *Column { return b.column(binaryColumn, name) }

// After adds the columns that add defines after column, each after the one
// before it, on MySQL and MariaDB. Other databases add them at the end:
//
//	table.After("password", func(table *db.Blueprint) {
//		table.String("address_line1")
//		table.String("address_line2").Nullable()
//		table.String("city")
//	})
func (b *Blueprint) After(column string, add func(table *Blueprint)) {
	start := len(b.commands)
	add(b)
	for _, command := range b.commands[start:] {
		if command.kind != addColumn {
			continue
		}
		if command.column.after == "" && !command.column.first {
			command.column.after = column
		}
		column = command.column.name
	}
}

// UUID adds a column for a UUID.
func (b *Blueprint) UUID(name string) *Column { return b.column(uuidColumn, name) }

// ULID adds a column for a ULID.
func (b *Blueprint) ULID(name string) *Column {
	c := b.column(charColumn, name)
	c.length = 26

	return c
}

// IPAddress adds a column for an IPv4 or IPv6 address.
func (b *Blueprint) IPAddress(name string) *Column { return b.column(ipAddressColumn, name) }

// MACAddress adds a column for a MAC address.
func (b *Blueprint) MACAddress(name string) *Column { return b.column(macAddressColumn, name) }

// Set adds a column that holds any number of values, on MySQL and MariaDB.
func (b *Blueprint) Set(name string, values ...string) *Column {
	if !b.mysql() {
		b.fail(fmt.Errorf("db: the set column `%s` runs on MySQL and MariaDB, not %s: use a JSON column", name, b.dialect))
	}
	if len(values) == 0 {
		b.fail(fmt.Errorf("db: the set column `%s` needs at least one value", name))
	}
	c := b.column(setColumn, name)
	c.values = values

	return c
}

// Vector adds a column for an embedding with the number of dimensions,
// which [Query.WhereVectorSimilarTo] searches. Vector columns run on
// PostgreSQL with the pgvector extension, which
// [SchemaBuilder.EnsureVectorExtension] installs, and on MariaDB 11.7 or later.
// [Column.Index] on a vector column adds a [Blueprint.VectorIndex].
func (b *Blueprint) Vector(name string, dimensions int) *Column {
	if b.dialect != Postgres && b.dialect != MariaDB {
		b.fail(fmt.Errorf("db: the vector column `%s` can't be created: %w", name, vectorError(b.dialect)))
	}
	if dimensions < 1 {
		b.fail(fmt.Errorf("db: the vector column `%s` needs at least one dimension", name))
	}
	c := b.column(vectorColumn, name)
	c.length = dimensions

	return c
}

// Geometry adds a column for a spatial value. PostgreSQL needs the PostGIS
// extension.
func (b *Blueprint) Geometry(name string) *Column { return b.column(geometryColumn, name) }

// Geography adds a column for a spatial value on the earth, in the WGS 84
// coordinates of GPS, SRID 4326. PostgreSQL needs the PostGIS extension.
func (b *Blueprint) Geography(name string) *Column { return b.column(geographyColumn, name) }

// Morphs adds the {name}_type and {name}_id columns that point at a row of
// any of several tables, and an index on both. The ID is an unsigned big
// integer:
//
//	table.Morphs("commentable")
func (b *Blueprint) Morphs(name string) { b.morphs(name, b.ForeignID, false) }

// NullableMorphs adds the columns of [Blueprint.Morphs], nullable.
func (b *Blueprint) NullableMorphs(name string) { b.morphs(name, b.ForeignID, true) }

// UUIDMorphs adds the columns of [Blueprint.Morphs] with a UUID.
func (b *Blueprint) UUIDMorphs(name string) { b.morphs(name, b.UUID, false) }

// NullableUUIDMorphs adds the columns of [Blueprint.UUIDMorphs], nullable.
func (b *Blueprint) NullableUUIDMorphs(name string) { b.morphs(name, b.UUID, true) }

// ULIDMorphs adds the columns of [Blueprint.Morphs] with a ULID.
func (b *Blueprint) ULIDMorphs(name string) { b.morphs(name, b.ULID, false) }

// NullableULIDMorphs adds the columns of [Blueprint.ULIDMorphs], nullable.
func (b *Blueprint) NullableULIDMorphs(name string) { b.morphs(name, b.ULID, true) }

func (b *Blueprint) morphs(name string, key func(name string) *Column, nullable bool) {
	kind, id := b.String(name+"_type"), key(name+"_id")
	if nullable {
		kind.Nullable()
		id.Nullable()
	}
	b.Index(name+"_type", name+"_id")
}

// ForeignID adds an unsigned big integer column for another table's ID,
// ready for [Column.Constrained]:
//
//	table.ForeignID("user_id").Constrained().CascadeOnDelete()
func (b *Blueprint) ForeignID(name string) *Column {
	return b.BigInteger(name).Unsigned()
}

// ForeignUUID adds a UUID column for another table's key.
func (b *Blueprint) ForeignUUID(name string) *Column { return b.UUID(name) }

// ForeignULID adds a ULID column for another table's key.
func (b *Blueprint) ForeignULID(name string) *Column { return b.ULID(name) }

// Timestamps adds nullable created_at and updated_at timestamps.
func (b *Blueprint) Timestamps() {
	b.Timestamp("created_at").Nullable()
	b.Timestamp("updated_at").Nullable()
}

// TimestampsTZ adds nullable created_at and updated_at timestamps with time
// zones.
func (b *Blueprint) TimestampsTZ() {
	b.TimestampTZ("created_at").Nullable()
	b.TimestampTZ("updated_at").Nullable()
}

// SoftDeletes adds a nullable deleted_at timestamp.
func (b *Blueprint) SoftDeletes() {
	b.Timestamp("deleted_at").Nullable()
}

// SoftDeletesTZ adds a nullable deleted_at timestamp with a time zone.
func (b *Blueprint) SoftDeletesTZ() {
	b.TimestampTZ("deleted_at").Nullable()
}

// RememberToken adds a nullable remember_token of 100 characters.
func (b *Blueprint) RememberToken() {
	b.String("remember_token").Length(100).Nullable()
}

// Indexes.

// Primary makes the columns the table's primary key.
func (b *Blueprint) Primary(columns ...string) *Index {
	return b.index(primaryIndex, columns)
}

// Unique adds a unique index on the columns, which refuses a second row with
// the same values.
func (b *Blueprint) Unique(columns ...string) *Index {
	return b.index(uniqueIndex, columns)
}

// Index adds an index on the columns.
func (b *Blueprint) Index(columns ...string) *Index {
	return b.index(plainIndex, columns)
}

// FullText adds a full-text index on the columns, for a [FullText] search
// on exactly those columns, on PostgreSQL, MySQL, and MariaDB.
func (b *Blueprint) FullText(columns ...string) *Index {
	if b.dialect == SQLite {
		b.fail(fmt.Errorf("db: the full-text index on `%s` can't be created: full-text indexes run on PostgreSQL, MySQL, and MariaDB, not SQLite", b.table))
	}

	return b.index(fullTextIndex, columns)
}

// SpatialIndex adds a spatial index on a [Blueprint.Geometry] or
// [Blueprint.Geography] column, on PostgreSQL, MySQL, and MariaDB. MySQL
// and MariaDB index only a column that isn't nullable.
func (b *Blueprint) SpatialIndex(columns ...string) *Index {
	if b.dialect == SQLite {
		b.fail(fmt.Errorf("db: the spatial index on `%s` can't be created: spatial indexes don't run on SQLite", b.table))
	}

	return b.index(spatialIndex, columns)
}

// VectorIndex adds a cosine-distance index on a [Blueprint.Vector] column,
// which speeds up [Query.WhereVectorSimilarTo] and
// [Query.OrderByVectorDistance]. MariaDB indexes only one vector column per
// table, and only one that isn't nullable.
func (b *Blueprint) VectorIndex(column string) *Index {
	if b.dialect != Postgres && b.dialect != MariaDB {
		b.fail(fmt.Errorf("db: the vector index on `%s` can't be created: %w", b.table, vectorError(b.dialect)))
	}

	return b.index(vectorIndex, []string{column})
}

// Check adds a check constraint, a condition in SQL that every row must
// meet. The database refuses an insert or an update that breaks it:
//
//	table.Check("products_price_check", "price >= 0")
//
// Write the condition for the database it runs on, with values written
// into it, not bound.
func (b *Blueprint) Check(name, condition string) {
	b.add(&schemaCommand{kind: addCheck, name: name, condition: condition})
}

func (b *Blueprint) index(kind indexKind, columns []string) *Index {
	if len(columns) == 0 {
		b.fail(fmt.Errorf("db: an index on `%s` needs at least one column", b.table))
	}
	index := &Index{kind: kind, columns: columns, name: indexName(b.table, kind.String(), columns)}
	b.add(&schemaCommand{kind: addIndex, index: index})

	return index
}

// indexName returns an index's conventional name, {table}_{columns}_{kind},
// such as users_email_unique.
func indexName(table, kind string, columns []string) string {
	name := strings.ToLower(table + "_" + strings.Join(columns, "_") + "_" + kind)

	return strings.NewReplacer("-", "_", ".", "_").Replace(name)
}

// Foreign adds a foreign key on the columns, which [ForeignKey.References]
// points at another table's columns:
//
//	table.Foreign("order_number").References("orders", "number")
func (b *Blueprint) Foreign(columns ...string) *ForeignKey {
	fk := &ForeignKey{columns: columns, name: indexName(b.table, "foreign", columns)}
	b.add(&schemaCommand{kind: addForeign, foreign: fk})

	return fk
}

// Changes to existing columns, indexes, and foreign keys.

// RenameColumn renames a column.
func (b *Blueprint) RenameColumn(from, to string) {
	b.add(&schemaCommand{kind: renameColumn, name: from, to: to})
}

// DropColumn drops the columns, and the indexes on them.
func (b *Blueprint) DropColumn(columns ...string) *DroppedColumns {
	command := &schemaCommand{kind: dropColumn, columns: columns}
	b.add(command)

	return &DroppedColumns{command}
}

// DroppedColumns are the columns that [Blueprint.DropColumn] drops. Their
// methods change how MySQL and MariaDB drop them, for a large table that
// must stay available.
type DroppedColumns struct {
	command *schemaCommand
}

// Instant drops the columns on MySQL and MariaDB by changing only the
// table's metadata, without copying its rows. When the database can't, the
// statement fails rather than copying the table. Other databases ignore
// it.
func (d *DroppedColumns) Instant() *DroppedColumns {
	d.command.instant = true

	return d
}

// Lock sets the strongest lock that MySQL and MariaDB may take on the table
// while they drop the columns, as [Column.Lock] does.
func (d *DroppedColumns) Lock(lock TableLock) *DroppedColumns {
	d.command.lock = lock

	return d
}

// DropTimestamps drops the columns that [Blueprint.Timestamps] adds.
func (b *Blueprint) DropTimestamps() {
	b.DropColumn("created_at", "updated_at")
}

// DropSoftDeletes drops the column that [Blueprint.SoftDeletes] adds.
func (b *Blueprint) DropSoftDeletes() {
	b.DropColumn("deleted_at")
}

// DropRememberToken drops the column that [Blueprint.RememberToken] adds.
func (b *Blueprint) DropRememberToken() {
	b.DropColumn("remember_token")
}

// DropPrimary drops the table's primary key.
func (b *Blueprint) DropPrimary() {
	b.add(&schemaCommand{kind: dropPrimary})
}

// DropUnique drops a unique index by its name, such as users_email_unique.
func (b *Blueprint) DropUnique(name string) {
	b.add(&schemaCommand{kind: dropIndex, name: name, index: &Index{kind: uniqueIndex}})
}

// DropIndex drops an index by its name, such as posts_user_id_index.
func (b *Blueprint) DropIndex(name string) {
	b.add(&schemaCommand{kind: dropIndex, name: name, index: &Index{kind: plainIndex}})
}

// DropFullText drops a full-text index by its name, such as
// posts_title_body_fulltext.
func (b *Blueprint) DropFullText(name string) {
	b.add(&schemaCommand{kind: dropIndex, name: name, index: &Index{kind: fullTextIndex}})
}

// DropSpatialIndex drops a spatial index by its name, such as
// places_location_spatialindex.
func (b *Blueprint) DropSpatialIndex(name string) {
	b.add(&schemaCommand{kind: dropIndex, name: name, index: &Index{kind: spatialIndex}})
}

// DropVectorIndex drops a vector index by its name, such as
// documents_embedding_vectorindex.
func (b *Blueprint) DropVectorIndex(name string) {
	b.add(&schemaCommand{kind: dropIndex, name: name, index: &Index{kind: vectorIndex}})
}

// DropCheck drops a check constraint by its name.
func (b *Blueprint) DropCheck(name string) {
	b.add(&schemaCommand{kind: dropCheck, name: name})
}

// DropMorphs drops the columns that [Blueprint.Morphs] adds, and their
// index.
func (b *Blueprint) DropMorphs(name string) {
	b.DropIndex(indexName(b.table, "index", []string{name + "_type", name + "_id"}))
	b.DropColumn(name+"_type", name+"_id")
}

// RenameIndex renames an index.
func (b *Blueprint) RenameIndex(from, to string) {
	b.add(&schemaCommand{kind: renameIndex, name: from, to: to})
}

// DropForeign drops a foreign key by its name, such as
// posts_user_id_foreign.
func (b *Blueprint) DropForeign(name string) {
	b.add(&schemaCommand{kind: dropForeign, name: name})
}

// DropConstrainedForeignID drops the foreign key on a column with its
// conventional name, then the column.
func (b *Blueprint) DropConstrainedForeignID(column string) {
	b.DropForeign(indexName(b.table, "foreign", []string{column}))
	b.DropColumn(column)
}

// finish adds the indexes that column modifiers asked for, after the
// blueprint's own commands, and reports a foreign key without a table.
func (b *Blueprint) finish() error {
	var columns []*Column
	for _, command := range b.commands {
		if command.kind == addColumn || command.kind == changeColumn {
			columns = append(columns, command.column)
		}
	}
	for _, c := range columns {
		switch {
		case c.primary:
			b.index(primaryIndex, []string{c.name})
		case c.unique:
			b.index(uniqueIndex, []string{c.name})
		case c.indexed && c.kind == vectorColumn:
			b.index(vectorIndex, []string{c.name})
		case c.indexed:
			b.index(plainIndex, []string{c.name})
		}
		if c.fullText {
			b.index(fullTextIndex, []string{c.name})
		}
		if c.spatialIndex {
			b.index(spatialIndex, []string{c.name})
		}
	}

	for _, command := range b.commands {
		if command.kind == addForeign && command.foreign.on == "" {
			b.fail(fmt.Errorf("db: the foreign key `%s` references no table: call References or Constrained", command.foreign.name))
		}
	}

	return b.err
}

// A Column is a column that a [Blueprint] adds or changes. Its modifiers
// change the column and return it, so they chain:
//
//	table.String("nickname").Length(50).Nullable().Comment("Shown next to posts")
type Column struct {
	blueprint *Blueprint
	kind      columnKind
	name      string

	length, precision, total, places int
	values                           []string

	unsigned, autoIncrement, nullable bool
	defaultValue                      any
	useCurrent, useCurrentOnUpdate    bool
	startingValue                     int64
	comment                           *string
	charset, collation                string
	after                             string
	first, invisible                  bool
	storedAs, virtualAs               string
	using                             string
	primary, unique, indexed          bool
	fullText, spatialIndex            bool
	fixed, instant                    bool
	lock                              TableLock
	change                            bool
}

type columnKind int

const (
	integerColumn columnKind = iota
	bigIntegerColumn
	mediumIntegerColumn
	smallIntegerColumn
	tinyIntegerColumn
	floatColumn
	doubleColumn
	decimalColumn
	booleanColumn
	charColumn
	stringColumn
	tinyTextColumn
	textColumn
	mediumTextColumn
	longTextColumn
	enumColumn
	jsonColumn
	jsonbColumn
	dateColumn
	timeColumn
	timeTZColumn
	dateTimeColumn
	dateTimeTZColumn
	timestampColumn
	timestampTZColumn
	yearColumn
	binaryColumn
	uuidColumn
	ipAddressColumn
	macAddressColumn
	setColumn
	geometryColumn
	geographyColumn
	vectorColumn
)

func (k columnKind) isInteger() bool {
	return k <= tinyIntegerColumn
}

// Nullable allows NULL in the column.
func (c *Column) Nullable() *Column {
	c.nullable = true

	return c
}

// Default sets the value an insert gets when it doesn't set the column. A
// string, number, or bool becomes a literal, and an [Expr] from [Raw] is
// copied into the SQL as written, such as db.Raw("current_date").
func (c *Column) Default(value any) *Column {
	switch v := value.(type) {
	case Expr:
		if len(v.Args) > 0 {
			c.blueprint.fail(fmt.Errorf("db: the default of `%s` can't have ? placeholders: write its values into the SQL", c.name))
		}
	case nil, string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
	default:
		c.blueprint.fail(fmt.Errorf("db: the default of `%s` is a %T: use a string, a number, a bool, or db.Raw", c.name, value))
	}
	c.defaultValue = value

	return c
}

// UseCurrent defaults a date or time column to the current time.
func (c *Column) UseCurrent() *Column {
	c.useCurrent = true

	return c
}

// UseCurrentOnUpdate sets a timestamp to the current time whenever its row
// changes, on MySQL and MariaDB.
func (c *Column) UseCurrentOnUpdate() *Column {
	c.useCurrentOnUpdate = true

	return c
}

// Unsigned makes an integer column unsigned on MySQL and MariaDB.
func (c *Column) Unsigned() *Column {
	c.unsigned = true

	return c
}

// AutoIncrement makes an integer column auto-incrementing, which also makes
// it the primary key.
func (c *Column) AutoIncrement() *Column {
	c.autoIncrement = true

	return c
}

// StartingValue sets the first value of an auto-incrementing column, on
// PostgreSQL, MySQL, and MariaDB.
func (c *Column) StartingValue(value int64) *Column {
	c.startingValue = value

	return c
}

// Length sets the length of a String, Char, or Binary column.
func (c *Column) Length(length int) *Column {
	c.length = length

	return c
}

// Precision sets the fractional digits of seconds a time column keeps, in
// place of the connection's [Config.TimePrecision], or the bits of
// precision of a Float. Give a time column at least the connection's
// precision, since the database rounds a time that has more digits than
// its column keeps.
func (c *Column) Precision(precision int) *Column {
	c.precision = precision

	return c
}

// Comment adds a comment on the column, on PostgreSQL, MySQL, and MariaDB.
func (c *Column) Comment(comment string) *Column {
	c.comment = &comment

	return c
}

// Charset sets a text column's character set on MySQL and MariaDB.
func (c *Column) Charset(charset string) *Column {
	c.charset = charset

	return c
}

// Collation sets a text column's collation.
func (c *Column) Collation(collation string) *Column {
	c.collation = collation

	return c
}

// After places a new column after another, on MySQL and MariaDB.
func (c *Column) After(column string) *Column {
	c.after = column

	return c
}

// First places a new column first, on MySQL and MariaDB.
func (c *Column) First() *Column {
	c.first = true

	return c
}

// Invisible leaves the column out of select *, on MySQL and MariaDB.
func (c *Column) Invisible() *Column {
	c.invisible = true

	return c
}

// StoredAs makes the column one the database computes from an expression
// when it writes the row, such as "price * quantity".
func (c *Column) StoredAs(expression string) *Column {
	c.storedAs = expression

	return c
}

// VirtualAs makes the column one the database computes from an expression
// each time it reads the column. PostgreSQL needs version 18 or later.
func (c *Column) VirtualAs(expression string) *Column {
	c.virtualAs = expression

	return c
}

func (c *Column) generated() bool {
	return c.storedAs != "" || c.virtualAs != ""
}

// Primary makes the column the table's primary key.
func (c *Column) Primary() *Column {
	c.primary = true

	return c
}

// Unique adds a unique index on the column.
func (c *Column) Unique() *Column {
	c.unique = true

	return c
}

// Index adds an index on the column.
func (c *Column) Index() *Column {
	c.indexed = true

	return c
}

// FullText adds a full-text index on the column, for [Query.WhereFullText],
// on PostgreSQL, MySQL, and MariaDB.
func (c *Column) FullText() *Column {
	c.fullText = true

	return c
}

// SpatialIndex adds a spatial index on a Geometry or Geography column,
// except on SQLite.
func (c *Column) SpatialIndex() *Column {
	c.spatialIndex = true

	return c
}

// Fixed makes a Binary column one of exactly its [Column.Length] bytes on
// MySQL and MariaDB, such as 16 for a UUID's bytes. Other databases ignore
// it.
func (c *Column) Fixed() *Column {
	if c.kind != binaryColumn {
		c.blueprint.fail(fmt.Errorf("db: Fixed is for Binary columns, but `%s` isn't one", c.name))
	}
	c.fixed = true

	return c
}

// Instant adds or changes the column on MySQL and MariaDB by changing only
// the table's metadata, without copying its rows, so a large table stays
// available. When the database can't, the statement fails rather than
// copying the table. Other databases ignore it.
func (c *Column) Instant() *Column {
	c.instant = true

	return c
}

// Lock sets the strongest lock that MySQL and MariaDB may take on the table
// while they add or change the column. When the change needs a stronger
// one, the statement fails rather than block reads or writes. Other
// databases ignore it:
//
//	table.String("coupon").Nullable().Lock(db.LockNone)
func (c *Column) Lock(lock TableLock) *Column {
	c.lock = lock

	return c
}

// A TableLock is the strongest lock that MySQL and MariaDB may take on a
// table while they change it, for [Column.Lock], [Index.Lock], and
// [ForeignKey.Lock].
type TableLock int

const (
	// LockNone lets reads and writes go on during the change, as lock=none.
	LockNone TableLock = iota + 1
	// LockShared lets reads go on while writes wait, as lock=shared.
	LockShared
	// LockExclusive makes reads and writes wait, as lock=exclusive.
	LockExclusive
)

// algorithmSQL returns MySQL's options for how it may change a table, with
// a comma before each, or "".
func algorithmSQL(dialect Dialect, instant bool, lock TableLock) string {
	if dialect != MySQL && dialect != MariaDB {
		return ""
	}
	var sql string
	if instant {
		sql += ", algorithm=instant"
	}
	if lock != 0 {
		sql += ", lock=" + [...]string{LockNone: "none", LockShared: "shared", LockExclusive: "exclusive"}[lock]
	}

	return sql
}

// Change makes the column replace the existing column of its name, in
// [SchemaBuilder.Alter]. List every modifier the column should keep: a nullable
// column that isn't marked Nullable again becomes not null.
func (c *Column) Change() *Column {
	if c.blueprint.creating {
		c.blueprint.fail(fmt.Errorf("db: the column `%s` can't change in Create, which makes a new table: use Alter", c.name))
	}
	c.change = true
	for _, command := range c.blueprint.commands {
		if command.column == c {
			command.kind = changeColumn
		}
	}

	return c
}

// Using converts the existing values of a changed column on PostgreSQL,
// such as "birthday::date".
func (c *Column) Using(expression string) *Column {
	c.using = expression

	return c
}

// Constrained adds a foreign key on the column that references id on the
// table its name implies: user_id references users. Use [Column.References]
// for another table or column.
func (c *Column) Constrained() *ForeignKey {
	return c.References(TableName(strings.TrimSuffix(c.name, "_id")))
}

// References adds a foreign key on the column that references the columns
// of table, or its id.
func (c *Column) References(table string, columns ...string) *ForeignKey {
	return c.blueprint.Foreign(c.name).References(table, columns...)
}

// An Index is an index that a [Blueprint] adds.
type Index struct {
	kind      indexKind
	columns   []string
	name      string
	algorithm string
	online    bool
	language  string
	lock      TableLock
}

type indexKind int

const (
	primaryIndex indexKind = iota
	uniqueIndex
	plainIndex
	fullTextIndex
	spatialIndex
	vectorIndex
)

func (k indexKind) String() string {
	return [...]string{"primary", "unique", "index", "fulltext", "spatialindex", "vectorindex"}[k]
}

// Name names the index, in place of its conventional name, such as
// users_email_unique.
func (i *Index) Name(name string) *Index {
	i.name = name

	return i
}

// Algorithm sets the kind of index, such as gin for a PostgreSQL jsonb
// column, or hash on MySQL.
func (i *Index) Algorithm(algorithm string) *Index {
	i.algorithm = algorithm

	return i
}

// Language sets a full-text index's text search configuration on
// PostgreSQL, english unless you set one. Search with the same
// [FullText.Language], so searches use the index.
func (i *Index) Language(language string) *Index {
	i.language = language

	return i
}

// Online builds the index without blocking writes on PostgreSQL, which
// builds it concurrently. That can't happen in a transaction, so use it in a
// [Migration] with NoTransaction. Other databases ignore it.
func (i *Index) Online() *Index {
	i.online = true

	return i
}

// Lock sets the strongest lock that MySQL and MariaDB may take on the table
// while they build the index, as [Column.Lock] does:
//
//	table.Index("coupon").Lock(db.LockNone)
func (i *Index) Lock(lock TableLock) *Index {
	i.lock = lock

	return i
}

// A ForeignKey is a foreign key that a [Blueprint] adds. Its methods choose
// what happens to a row when the row it references is deleted or its key
// changes.
type ForeignKey struct {
	columns    []string
	on         string
	references []string
	onDelete   string
	onUpdate   string
	name       string
	deferrable bool
	lock       TableLock
}

// References points the foreign key at the columns of table, or at its id.
func (f *ForeignKey) References(table string, columns ...string) *ForeignKey {
	if len(columns) == 0 {
		columns = []string{"id"}
	}
	f.on, f.references = table, columns

	return f
}

// Name names the foreign key, in place of its conventional name, such as
// posts_user_id_foreign.
func (f *ForeignKey) Name(name string) *ForeignKey {
	f.name = name

	return f
}

// CascadeOnDelete deletes the row when the row it references is deleted.
func (f *ForeignKey) CascadeOnDelete() *ForeignKey { return f.setOnDelete("cascade") }

// RestrictOnDelete refuses to delete a row that others reference.
func (f *ForeignKey) RestrictOnDelete() *ForeignKey { return f.setOnDelete("restrict") }

// NullOnDelete sets the key to NULL when the row it references is deleted.
func (f *ForeignKey) NullOnDelete() *ForeignKey { return f.setOnDelete("set null") }

// NoActionOnDelete refuses to delete a row that others reference, checked
// at the end of the statement.
func (f *ForeignKey) NoActionOnDelete() *ForeignKey { return f.setOnDelete("no action") }

// CascadeOnUpdate changes the key when the key it references changes.
func (f *ForeignKey) CascadeOnUpdate() *ForeignKey { return f.setOnUpdate("cascade") }

// RestrictOnUpdate refuses to change a key that others reference.
func (f *ForeignKey) RestrictOnUpdate() *ForeignKey { return f.setOnUpdate("restrict") }

// NullOnUpdate sets the key to NULL when the key it references changes.
func (f *ForeignKey) NullOnUpdate() *ForeignKey { return f.setOnUpdate("set null") }

// NoActionOnUpdate refuses to change a key that others reference, checked
// at the end of the statement.
func (f *ForeignKey) NoActionOnUpdate() *ForeignKey { return f.setOnUpdate("no action") }

// Deferrable lets a transaction delay the foreign key's check until it
// commits, as [SchemaBuilder.WithoutForeignKeyConstraints] does on PostgreSQL.
// MySQL and MariaDB ignore it.
func (f *ForeignKey) Deferrable() *ForeignKey {
	f.deferrable = true

	return f
}

// Lock sets the strongest lock that MySQL and MariaDB may take on the table
// while they add the foreign key, as [Column.Lock] does.
func (f *ForeignKey) Lock(lock TableLock) *ForeignKey {
	f.lock = lock

	return f
}

func (f *ForeignKey) setOnDelete(action string) *ForeignKey {
	f.onDelete = action

	return f
}

func (f *ForeignKey) setOnUpdate(action string) *ForeignKey {
	f.onUpdate = action

	return f
}

// TableName returns the table that a name implies: the name in snake case,
// with its last word plural, so BlogPost and blog_post are blog_posts. A
// model's table and the table that [Column.Constrained] references are
// named this way.
func TableName(name string) string {
	return str.Plural(str.Snake(name))
}
