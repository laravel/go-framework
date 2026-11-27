// Package searchengine holds what package search hands an engine: the index
// that a model's search tags declare, the documents the index stores, and the
// searches it answers. An engine stores documents and answers searches with
// keys, and package search loads the models.
package searchengine

import (
	"context"
	"encoding"
	"reflect"
	"time"
)

// Match is how a search's terms match a text field.
type Match int

const (
	// NoMatch is a field that the terms don't match, such as a filter.
	NoMatch Match = iota
	// Contains matches the terms anywhere in the field, tagged text.
	Contains
	// Prefix matches the terms at the start of the field, tagged prefix.
	Prefix
	// FullText matches the field's words, tagged fulltext.
	FullText
)

// Field is a tagged field of a model.
type Field struct {
	// Column is the field's column, which names it in documents, filters,
	// and orders.
	Column string
	// Index is the field's index path in the model's struct.
	Index []int
	// Type is the field's Go type.
	Type reflect.Type
	// Match is how the terms match the field, or NoMatch.
	Match Match
	// Weight ranks matches in the field above matches in lighter fields.
	// It's 1 unless the tag sets it.
	Weight int
	// Filter and Sort report whether searches may filter and sort by the
	// field.
	Filter, Sort bool
}

// Index is a searchable model's declaration: the index's name, the model's
// key, and its tagged fields.
type Index struct {
	// Name is the index's name, with the configured prefix.
	Name string
	// Model is the model's type.
	Model reflect.Type
	// Table is the model's table.
	Table string
	// Key is the model's key, which every document holds.
	Key Field
	// Fields are the tagged fields, in the struct's order. The key is
	// among them only when it's tagged.
	Fields []Field
}

// Field returns the tagged field or the key whose column is column.
func (ix *Index) Field(column string) (Field, bool) {
	for _, f := range ix.Fields {
		if f.Column == column {
			return f, true
		}
	}
	if column == ix.Key.Column {
		return ix.Key, true
	}

	return Field{}, false
}

// Document returns the document that the index holds for the model that
// v holds.
func (ix *Index) Document(v reflect.Value) Document {
	values := map[string]any{ix.Key.Column: Value(v.FieldByIndex(ix.Key.Index).Interface())}
	for _, f := range ix.Fields {
		values[f.Column] = Value(v.FieldByIndex(f.Index).Interface())
	}

	return Document{Key: v.FieldByIndex(ix.Key.Index).Interface(), Values: values}
}

// Document is a model as an index stores it.
type Document struct {
	// Key is the model's key, as its Go type holds it.
	Key any
	// Values holds the key and each tagged field under its column, as
	// [Value] returns them.
	Values map[string]any
}

// Op is a filter's comparison.
type Op int

// The comparisons a filter makes. In and NotIn compare with a []any.
const (
	Eq Op = iota
	Ne
	Lt
	Le
	Gt
	Ge
	In
	NotIn
)

// Filter keeps the documents whose column compares with Value.
type Filter struct {
	Column string
	Op     Op
	// Value is the value as the application passed it. For In and NotIn,
	// it's a slice.
	Value any
}

// Order sorts the documents by a column.
type Order struct {
	Column string
	Desc   bool
}

// Search is what a search asks an engine.
type Search struct {
	// Terms is the query, which isn't blank.
	Terms   string
	Filters []Filter
	// Orders are the search's orders. Without any, the engine orders by
	// relevance.
	Orders []Order
	// Offset skips the first matches, and Limit, when positive, keeps at
	// most that many.
	Offset, Limit int
}

// Hits are the keys an engine found, in its order, and the number of
// documents that matched in all.
type Hits struct {
	Keys  []any
	Total int
}

// Engine stores documents and answers searches.
type Engine interface {
	// Upsert stores documents, replacing the documents with their keys.
	Upsert(ctx context.Context, index *Index, documents []Document) error
	// Delete removes the documents with keys. Keys it doesn't hold are
	// ignored.
	Delete(ctx context.Context, index *Index, keys []any) error
	// Search returns the keys of the documents that match search.
	Search(ctx context.Context, index *Index, search Search) (Hits, error)
	// Flush removes every document from the index.
	Flush(ctx context.Context, index *Index) error
}

// InstallFake puts engine in place of the engine of the application that
// ctx carries, and reports false when the application has a fake already.
// Package search sets it.
var InstallFake func(ctx context.Context, engine Engine) bool

// Value returns v as an index stores it: a time as Unix seconds, an integer
// as an int64 or uint64, a float as a float64, a text marshaler as its text,
// a string or a bool as itself, and a nil pointer as nil.
func Value(v any) any {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil
	}
	switch value := rv.Interface().(type) {
	case time.Time:
		return value.Unix()
	case encoding.TextMarshaler:
		text, err := value.MarshalText()
		if err != nil {
			return nil
		}
		return string(text)
	}
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint()
	case reflect.Float32, reflect.Float64:
		return rv.Float()
	case reflect.String:
		return rv.String()
	case reflect.Bool:
		return rv.Bool()
	}

	return rv.Interface()
}

// Values returns each element of the slice v as [Value] does.
func Values(v any) []any {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return []any{Value(v)}
	}
	values := make([]any, rv.Len())
	for i := range rv.Len() {
		values[i] = Value(rv.Index(i).Interface())
	}

	return values
}
