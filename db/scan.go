package db

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/str"
)

// A Field is a struct field that maps to a column.
type Field struct {
	// Column is the column's name.
	Column string
	// Index is the field's index, for [reflect.Value.FieldByIndex].
	Index []int
}

// Fields returns the columns of a struct type. A field's column is its name
// in snake case, so PublishedAt is published_at, unless a db tag names
// another column, as in db:"email_address". A db:"-" field isn't a column,
// nor is a field with a model tag, which holds a relationship or a count
// that the model package loads. An embedded struct or pointer to a struct
// adds its fields, as encoding/json does.
//
// A struct field tagged db:",embed" holds a value over several columns,
// such as a price's amount and currency. Its columns are its fields', each
// after the field's own column and _, so Total Money reads total_amount
// and total_currency, and db:"price,embed" reads price_amount and
// price_currency.
func Fields(t reflect.Type) []Field {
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

// ColumnName returns the column for a Go field name: the name in snake
// case, so UserID is user_id and PublishedAt is published_at.
func ColumnName(name string) string {
	return str.Snake(name)
}

// A source is where scanned rows come from: the table a query read, and
// whether it read every column, in which case each field of a struct must
// have one.
type source struct {
	table       string
	everyColumn bool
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
	fields, err := columnFields(slice.Type().Elem(), columns, from)
	if err != nil {
		return err
	}
	for rows.Next() {
		item := reflect.New(slice.Type().Elem())
		if err := scanRow(rows, fields, item); err != nil {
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

	return scanRow(rows, fields, ptr)
}

// columnFields returns the index of the field that each column scans into,
// or nil for a column without one. It returns nil for a type that scans
// whole: a single value, a time, a [crypt.Encrypted], or a type with a Scan
// or an UnmarshalText method. When the query read every column, a field without one is an
// error, since the struct and the table disagree.
func columnFields(t reflect.Type, columns []string, from source) ([][]int, error) {
	if t.Kind() != reflect.Struct || t == timeType || textual(t) || reflect.PointerTo(t).Implements(scannerType) || reflect.PointerTo(t).Implements(encryptedColumnType) {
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
// returned for its type.
func scanRow(rows *rows, fields [][]int, ptr reflect.Value) error {
	if fields == nil {
		return rows.Scan(rows.db.target(ptr.Elem()))
	}

	dests := make([]any, len(fields))
	for i, index := range fields {
		if index == nil {
			dests[i] = new(any)
			continue
		}
		dests[i] = rows.db.target(field(ptr.Elem(), index))
	}

	return rows.Scan(dests...)
}

// Value returns the field in the struct v, which must be addressable,
// allocating the nil embedded pointers on the way to it.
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
