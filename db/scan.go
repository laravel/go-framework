package db

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"go.laravel.com/str"
)

// Field maps an exported struct field to its database column name and
// reflection index path.
type Field struct {
	// Column is the database column name for this field.
	Column string
	// Index is the field index path passed to [reflect.Value.FieldByIndex].
	Index []int
}

// Fields returns the database column mappings for struct type t. Each exported
// field maps to the snake-case form of its name (for example, PublishedAt maps
// to published_at) unless a db struct tag specifies another name such as
// `db:"email_address"`. Fields tagged `db:"-"` and fields with a model tag are
// skipped. Anonymous embedded structs and pointers to structs contribute their
// fields, matching encoding/json behavior.
//
// A struct field tagged `db:",embed"` flattens its fields into prefixed columns
// using the outer column name followed by an underscore. For example, a Total
// Money field maps to total_amount and total_currency, and `db:"price,embed"`
// maps to price_amount and price_currency. Fields panics if `db:",embed"` is
// applied to a non-struct field or a [time.Time].
//
// The mappings are computed once per type and shared, so callers must not
// modify them.
func Fields(t reflect.Type) []Field {
	if fields, ok := typeFields.Load(t); ok {
		return fields.([]Field)
	}
	fields, _ := typeFields.LoadOrStore(t, slices.Clip(fieldsOf(t)))

	return fields.([]Field)
}

// typeFields caches [Fields] by struct type.
var typeFields sync.Map

// fieldsOf computes the column mappings that [Fields] returns.
func fieldsOf(t reflect.Type) []Field {
	var out []Field
	for i := range t.NumField() {
		f := t.Field(i)
		tag, options, _ := strings.Cut(f.Tag.Get("db"), ",")
		if _, relationship := f.Tag.Lookup("model"); tag == "-" || relationship {
			continue
		}
		if embedded := f.Type; f.Anonymous && tag == "" {
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			// Reflection can't allocate an unexported embedded pointer.
			allocatable := f.IsExported() || f.Type.Kind() != reflect.Pointer
			if embedded.Kind() == reflect.Struct && embedded != timeType && allocatable {
				for _, inner := range Fields(embedded) {
					out = append(out, Field{Column: inner.Column, Index: append([]int{i}, inner.Index...)})
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}

		column := tag
		if column == "" {
			column = ColumnName(f.Name)
		}
		if slices.Contains(strings.Split(options, ","), "embed") {
			if f.Type.Kind() != reflect.Struct || f.Type == timeType {
				panic(fmt.Sprintf("db: %s.%s is tagged db:\",embed\", so it's a struct whose fields are columns, but it's a %s", t.Name(), f.Name, f.Type))
			}
			for _, inner := range Fields(f.Type) {
				out = append(out, Field{Column: column + "_" + inner.Column, Index: append([]int{i}, inner.Index...)})
			}
			continue
		}
		out = append(out, Field{Column: column, Index: []int{i}})
	}

	return out
}

// ColumnName converts a Go struct field name to its snake-case database column
// name, turning UserID into user_id and PublishedAt into published_at.
func ColumnName(name string) string {
	return str.Snake(name)
}

// A source is where scanned rows come from: the table a query read, and
// whether it read every column, in which case each field of a struct must
// have one.
type source struct {
	table       string
	everyColumn bool
	// keys records the page keys that the rows hold, or is nil.
	keys *pageKeys
}

// scanAll scans every row into dst, a pointer to a slice.
func scanAll(rows *rows, dst any, from source) error {
	defer rows.Close()

	return scanSet(rows, dst, from)
}

// scanSet scans every row of the current result set into dst, a pointer to
// a slice, and leaves rows open for the next set.
func scanSet(rows *rows, dst any, from source) error {
	slice := reflect.ValueOf(dst)
	if slice.Kind() != reflect.Pointer || slice.Elem().Kind() != reflect.Slice {
		panic(fmt.Sprintf("db: scanning rows needs a pointer to a slice, but it was given %T", dst))
	}
	slice = slice.Elem()
	slice.SetLen(0)

	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	keys, columns, err := scanKeys(rows, columns, from.keys)
	if err != nil {
		return err
	}
	element := slice.Type().Elem()
	plan, err := scanPlanFor(element, columns, from, rows.db.dialect)
	if err != nil {
		return err
	}
	scanner := newRowScanner(rows.db, plan, keys)
	for rows.Next() {
		item := reflect.New(element)
		if err := scanner.scan(rows, item); err != nil {
			return err
		}
		slice.Set(reflect.Append(slice, item.Elem()))
	}

	return rows.Err()
}

// scanOne scans the first row into dst, a pointer.
func scanOne(rows *rows, dst any, from source) error {
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	ptr := reflect.ValueOf(dst)
	plan, err := scanPlanFor(ptr.Type().Elem(), columns, from, rows.db.dialect)
	if err != nil {
		return err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return &NotFoundError{Table: from.table}
	}

	return newRowScanner(rows.db, plan, nil).scan(rows, ptr)
}

// scansWhole reports whether t scans as a single column value rather than a
// struct whose fields map to columns.
func scansWhole(t reflect.Type) bool {
	return t.Kind() != reflect.Struct || t == timeType || textual(t) || reflect.PointerTo(t).Implements(scannerType) || reflect.PointerTo(t).Implements(encryptedColumnType)
}

// A scanPlan is how a result set's columns scan into one type. It is
// computed once per type, dialect, and column list, so a row doesn't repeat
// the field lookup and the kind checks that db.target makes.
type scanPlan struct {
	// whole reports that the type scans as one value rather than by field:
	// a scalar, a time, a [crypt.Encrypted], or a type with a Scan or an
	// UnmarshalText method.
	whole bool
	// steps hold how each column scans, in column order.
	steps []scanStep
}

// A scanStep is how one column scans: the field it sets, and how the column
// reads it.
type scanStep struct {
	index []int
	kind  scanKind
}

type scanKind uint8

const (
	// scanDiscard is a column without a field.
	scanDiscard scanKind = iota
	// scanPlain sets the field from the column as database/sql reads it.
	scanPlain
	// scanText unmarshals the column's text into a [textual] field.
	scanText
	// scanSQLiteTime reads the text that SQLite stores an expression's time
	// as.
	scanSQLiteTime
	// scanEncrypted decrypts the column into a [crypt.Encrypted] field.
	scanEncrypted
)

var wholeScanPlan = &scanPlan{whole: true}

// scanPlanKey identifies a plan: a type, the dialect that reads its
// columns, whether the query read every column, and the columns themselves.
type scanPlanKey struct {
	typ         reflect.Type
	dialect     Dialect
	everyColumn bool
	columns     string
}

// scanPlans caches the plans by type, dialect, and columns. A fault in a
// struct's columns names the table it read, so only plans that fit are
// cached.
var scanPlans sync.Map

// scanPlanFor returns the plan that scans columns into t, or the whole-value
// plan for a type that scans as one value. When the query read every column,
// a field without one is an error, since the struct and the table disagree.
func scanPlanFor(t reflect.Type, columns []string, from source, d Dialect) (*scanPlan, error) {
	if scansWhole(t) {
		return wholeScanPlan, nil
	}

	key := scanPlanKey{t, d, from.everyColumn, strings.Join(columns, "\x00")}
	if plan, ok := scanPlans.Load(key); ok {
		return plan.(*scanPlan), nil
	}
	plan, err := buildScanPlan(t, columns, from, d)
	if err != nil {
		return nil, err
	}
	stored, _ := scanPlans.LoadOrStore(key, plan)

	return stored.(*scanPlan), nil
}

func buildScanPlan(t reflect.Type, columns []string, from source, d Dialect) (*scanPlan, error) {
	read := make(map[string]bool, len(columns))
	for _, column := range columns {
		read[column] = true
	}
	fields := make(map[string]Field, len(columns))
	var missing []string
	for _, f := range Fields(t) {
		fields[f.Column] = f
		if from.everyColumn && !read[f.Column] {
			missing = append(missing, fmt.Sprintf("%s for %s.%s", f.Column, t.Name(), t.FieldByIndex(f.Index).Name))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("db: %s has no column %s: name the column in a db tag, such as db:\"column_name\", or tag a field that isn't a column db:\"-\"", from.table, strings.Join(missing, ", "))
	}

	steps := make([]scanStep, len(columns))
	for i, column := range columns {
		f, ok := fields[column]
		if !ok {
			steps[i] = scanStep{kind: scanDiscard}
			continue
		}
		steps[i] = scanStep{index: f.Index, kind: scanKindFor(t.FieldByIndex(f.Index).Type, d)}
	}

	return &scanPlan{steps: steps}, nil
}

// scanKindFor returns how a column scans into a field of type t.
func scanKindFor(t reflect.Type, d Dialect) scanKind {
	base := t
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	switch {
	case base == timeType && d == SQLite:
		return scanSQLiteTime
	case textual(base):
		return scanText
	case reflect.PointerTo(base).Implements(encryptedColumnType):
		return scanEncrypted
	}

	return scanPlain
}

// A rowScanner scans a set's rows by a plan, reusing one destination for
// each column and one for the columns without a field.
type rowScanner struct {
	plan  *scanPlan
	db    *DB
	dests []any
	keys  *keyScan
	// keyDests holds a destination for each column, in key order.
	keyDests []any
	// discard receives the columns without a field.
	discard any
}

func newRowScanner(db *DB, plan *scanPlan, keys *keyScan) *rowScanner {
	sc := &rowScanner{plan: plan, db: db, keys: keys}
	if !plan.whole {
		sc.dests = make([]any, len(plan.steps))
	}
	if keys != nil {
		sc.keyDests = make([]any, len(keys.at))
	}

	return sc
}

// scan scans the current row into ptr by the plan, and records the row's
// page keys when the scanner has them.
func (sc *rowScanner) scan(rows *rows, ptr reflect.Value) error {
	if sc.keys != nil {
		return sc.scanKeyed(rows, ptr)
	}
	if sc.plan.whole {
		return rows.Scan(sc.db.target(ptr.Elem()))
	}
	sc.targets(ptr.Elem())

	return rows.Scan(sc.dests...)
}

// scanKeyed scans the current row into ptr and its key columns into the
// page's keys.
func (sc *rowScanner) scanKeyed(rows *rows, ptr reflect.Value) error {
	keys := sc.keys
	var plain []any
	if sc.plan.whole {
		read := 0
		for _, k := range keys.at {
			if k < 0 {
				read++
			}
		}
		if read != 1 {
			return fmt.Errorf("db: a %s holds one column, but the query reads %d", ptr.Elem().Type(), read)
		}
		plain = []any{sc.db.target(ptr.Elem())}
	} else {
		sc.targets(ptr.Elem())
		plain = sc.dests
	}

	values, dests := keys.targets(), sc.keyDests
	for i, k := range keys.at {
		if k >= 0 {
			dests[i] = sc.db.target(values[k])
			continue
		}
		dests[i], plain = plain[0], plain[1:]
	}
	if err := rows.Scan(dests...); err != nil {
		return err
	}
	keys.add(values)

	return nil
}

// targets fills the destination of each column for the row at elem.
func (sc *rowScanner) targets(elem reflect.Value) {
	for i, step := range sc.plan.steps {
		if step.index == nil {
			sc.dests[i] = &sc.discard
			continue
		}
		value := field(elem, step.index)
		switch step.kind {
		case scanText:
			sc.dests[i] = fieldScanner{value, readText}
		case scanSQLiteTime:
			sc.dests[i] = fieldScanner{value, readSQLiteTime}
		case scanEncrypted:
			sc.dests[i] = fieldScanner{value, sc.db.readEncrypted}
		default:
			sc.dests[i] = value.Addr().Interface()
		}
	}
}

// Value returns the field within addressable struct v, allocating any nil
// embedded struct pointers along [Field.Index].
func (f Field) Value(v reflect.Value) reflect.Value {
	return field(v, f.Index)
}

// field returns the field of v at index, allocating the embedded pointers
// on the way to it.
func field(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}

	return v
}
