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
	fields, err := columnFields(slice.Type().Elem(), columns, from)
	if err != nil {
		return err
	}
	for n := 0; rows.Next(); n++ {
		slice.Grow(1)
		slice.SetLen(n + 1)
		item := slice.Index(n)
		item.SetZero()
		if err := scanRow(rows, fields, item.Addr(), keys); err != nil {
			slice.SetLen(n)
			return err
		}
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
	fields, err := columnFields(ptr.Type().Elem(), columns, from)
	if err != nil {
		return err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return &NotFoundError{Table: from.table}
	}

	return scanRow(rows, fields, ptr, nil)
}

// scansWhole reports whether t scans as a single column value rather than a
// struct whose fields map to columns.
func scansWhole(t reflect.Type) bool {
	return t.Kind() != reflect.Struct || t == timeType || textual(t) || reflect.PointerTo(t).Implements(scannerType) || reflect.PointerTo(t).Implements(encryptedColumnType)
}

// columnFields returns the index of the field that each column scans into,
// or nil for a column without one. It returns nil for a type that scans
// whole: a single value, a time, a [crypt.Encrypted], or a type with a Scan
// or an UnmarshalText method. When the query read every column, a field without one is an
// error, since the struct and the table disagree.
func columnFields(t reflect.Type, columns []string, from source) ([][]int, error) {
	if scansWhole(t) {
		return nil, nil
	}

	read := map[string]bool{}
	for _, column := range columns {
		read[column] = true
	}
	byColumn := map[string][]int{}
	var missing []string
	for _, f := range Fields(t) {
		byColumn[f.Column] = f.Index
		if from.everyColumn && !read[f.Column] {
			missing = append(missing, fmt.Sprintf("%s for %s.%s", f.Column, t.Name(), t.FieldByIndex(f.Index).Name))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("db: %s has no column %s: name the column in a db tag, such as db:\"column_name\", or tag a field that isn't a column db:\"-\"", from.table, strings.Join(missing, ", "))
	}

	fields := make([][]int, len(columns))
	for i, column := range columns {
		fields[i] = byColumn[column]
	}

	return fields, nil
}

// scanRow scans the current row into ptr, by the fields that columnFields
// returned for its type, and records the row's page keys when keys isn't
// nil.
func scanRow(rows *rows, fields [][]int, ptr reflect.Value, keys *keyScan) error {
	if keys == nil {
		if fields == nil {
			return rows.Scan(rows.db.target(ptr.Elem()))
		}
		return rows.Scan(rowTargets(rows.db, fields, ptr)...)
	}

	plain := rowTargets(rows.db, fields, ptr)
	if fields == nil {
		read := 0
		for _, k := range keys.at {
			if k < 0 {
				read++
			}
		}
		if read != 1 {
			return fmt.Errorf("db: a %s holds one column, but the query reads %d", ptr.Elem().Type(), read)
		}
		plain = []any{rows.db.target(ptr.Elem())}
	}
	values := keys.targets()
	dests := make([]any, 0, len(keys.at))
	for _, k := range keys.at {
		if k >= 0 {
			dests = append(dests, rows.db.target(values[k]))
			continue
		}
		dests, plain = append(dests, plain[0]), plain[1:]
	}
	if err := rows.Scan(dests...); err != nil {
		return err
	}
	keys.add(values)

	return nil
}

// rowTargets returns the destination of each column, by the fields that
// columnFields returned.
func rowTargets(db *DB, fields [][]int, ptr reflect.Value) []any {
	dests := make([]any, len(fields))
	for i, index := range fields {
		if index == nil {
			dests[i] = new(any)
			continue
		}
		dests[i] = db.target(field(ptr.Elem(), index))
	}

	return dests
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
