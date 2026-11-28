package search

import (
	"context"
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"go.laravel.com/db"
)

// Engine stores the documents of searchable models and answers searches with
// their keys. It never sees a model or a query: Laravel turns each search into
// a [Request] and loads the models of the [Hits] the engine returns.
//
// Laravel ships the meilisearch, typesense, turbopuffer, and discard engines,
// and searches the database without an Engine. Register another engine by
// name in laravel.Options.SearchEngines, and select it with SEARCH_ENGINE.
// An Engine is safe for concurrent use.
type Engine interface {
	// Upsert stores documents in the index, replacing the documents with
	// their keys. An engine that creates indexes on demand creates a missing
	// index first.
	Upsert(ctx context.Context, index *Index, documents []Document) error
	// Delete removes the documents with keys, each as documents hold it
	// under the key's column, such as an int64 or a string. Keys the index
	// doesn't hold, and a missing index, are ignored.
	Delete(ctx context.Context, index *Index, keys []any) error
	// Search returns the keys of the documents that match request, in the
	// engine's order. A missing index has no hits. An engine that can't run
	// the request's Mode returns an error that says so.
	Search(ctx context.Context, index *Index, request Request) (Hits, error)
	// Flush removes every document from the index.
	Flush(ctx context.Context, index *Index) error
	// SyncIndex creates the index when it's missing and updates the
	// settings the index's fields derive, such as which fields are
	// filterable, and reports whether it created the index. Running it
	// again changes nothing.
	SyncIndex(ctx context.Context, index *Index) (created bool, err error)
	// DeleteIndex deletes the index called name, with its documents and
	// settings. A missing index is ignored.
	DeleteIndex(ctx context.Context, name string) error
}

// Index is what a searchable model's search tags declare: the index's name,
// the model's key, and the fields its documents hold.
type Index struct {
	// Name is the index's name, after SEARCH_PREFIX, such as posts.
	Name string
	// Model is the model's type.
	Model reflect.Type
	// Key is the model's key, which every document holds under its column.
	Key Field
	// Fields are the tagged fields, in the order the struct declares them:
	// the model's, or its document struct's when it has a SearchDocument
	// method. The key is among them only when it's tagged.
	Fields []Field
}

// Field is a tagged field of a model or a document struct.
type Field struct {
	// Column names the field in documents, filters, and orders. It's the
	// model's column, and for a document struct, the column a model field
	// of the same name would have.
	Column string
	// Kind is the kind of value documents hold for the field.
	Kind Kind
	// Optional reports whether the field is a pointer, which documents
	// hold as null when it's nil.
	Optional bool
	// Match is how the terms match the field, or NoMatch for a field that's
	// only filtered or sorted by.
	Match Match
	// Weight ranks matches in the field above matches in lighter fields.
	// It's 1 unless the tag sets it.
	Weight int
	// Filter and Sort report whether searches may filter and sort by the
	// field.
	Filter, Sort bool
	// Dimensions is the number of components of an embedding field's
	// vectors, from its dimensions=N tag option. It's 0 for other fields.
	Dimensions int

	// path is the field's index path in its struct, and goType is its Go
	// type.
	path   []int
	goType reflect.Type
}

// Kind is the kind of value a [Field] holds in documents.
type Kind int

const (
	// String is text, which a string field or a field that marshals to
	// text, such as a UUID, holds.
	String Kind = iota
	// Int is an integer, which integer fields hold, and time.Time fields
	// hold as Unix seconds.
	Int
	// Float is a floating-point number.
	Float
	// Bool is true or false.
	Bool
	// Vector is an embedding, a db.Vector, which only a field tagged
	// embedding holds. Documents hold nil until the row is embedded.
	Vector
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

// Text returns the fields that the terms match: those tagged text, prefix, or
// fulltext.
func (ix *Index) Text() []Field {
	var text []Field
	for _, f := range ix.Fields {
		if f.Match != NoMatch {
			text = append(text, f)
		}
	}

	return text
}

// Embedding returns the field tagged embedding, whose vectors semantic and
// hybrid searches compare, if the index has one.
func (ix *Index) Embedding() (Field, bool) {
	for _, f := range ix.Fields {
		if f.Kind == Vector {
			return f, true
		}
	}

	return Field{}, false
}

// Document is a model as an index stores it.
type Document struct {
	// Key is the model's key, as its Go type holds it.
	Key any
	// Values holds the key and each tagged field under its column. Text is
	// a string, integers and times are int64 or uint64, floats are float64,
	// booleans are bool, an embedding is a db.Vector, and a nil pointer or
	// vector is nil.
	Values map[string]any
}

// Op is a filter's comparison.
type Op int

// The comparisons a [Filter] makes.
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
	// Value is the value as documents hold it, such as a time as Unix
	// seconds. For In and NotIn, it's a []any of such values.
	Value any
}

// Order sorts the documents by a column.
type Order struct {
	Column string
	Desc   bool
}

// Mode is how a search ranks its matches.
type Mode int

const (
	// TextSearch ranks the documents whose text fields match the terms.
	TextSearch Mode = iota
	// SemanticSearch ranks the documents by the cosine similarity of their
	// embedding to the terms' embedding, most similar first, without
	// matching their text.
	SemanticSearch
	// HybridSearch fuses the text ranking and the semantic ranking.
	HybridSearch
)

// Request is what a search asks an engine.
type Request struct {
	// Terms are the search's terms, which aren't blank.
	Terms string
	// Mode is how the search ranks its matches. Semantic and hybrid
	// searches have no Orders.
	Mode Mode
	// Vector is the terms' embedding, from the application's embedder,
	// for a semantic or hybrid search of a model with an embedding field.
	// It's nil for a model without one, whose engine embeds the terms
	// itself, or returns an error that says how to embed them.
	Vector db.Vector
	// MinSimilarity is the least cosine similarity, from 0 to 1, of a
	// semantic or hybrid search's semantic matches.
	MinSimilarity float64
	// TextWeight and SemanticWeight weigh a hybrid search's text and
	// semantic rankings, each positive.
	TextWeight, SemanticWeight float64
	// Filters keep the documents that pass every filter.
	Filters []Filter
	// Orders sort the matches in place of relevance. Without any, the
	// engine orders by relevance.
	Orders []Order
	// Offset skips the first matches, and Limit, which is positive, keeps at
	// most that many.
	Offset, Limit int
	// Count reports whether the search needs [Hits.Total], as
	// Builder.Paginate does. An engine that counts with a request of its
	// own may skip it otherwise.
	Count bool
	// Options are the engine's own parameters from Builder.Options, which
	// the engine merges into its request.
	Options map[string]any
}

// ConflictingOption returns an error naming the first of options, by name,
// that the engine can't send beside a parameter it set for the search, which
// sent reports. conflicts maps each such option to the parameters it
// conflicts with, such as Turbopuffer's top_k to limit. An option with the
// name of a parameter the engine set replaces it instead.
func ConflictingOption(engine string, options map[string]any, sent func(name string) bool, conflicts map[string][]string) error {
	for _, name := range slices.Sorted(maps.Keys(options)) {
		for _, other := range conflicts[name] {
			if sent(other) {
				return fmt.Errorf("search: Options sets `%s`, which %s can't take beside `%s`, which Laravel sets for the search's page; set `%s` in Options instead, which replaces Laravel's value", name, engine, other, other)
			}
		}
	}

	return nil
}

// PagingOption returns an error naming the first of options, by name, that
// is one of the engine's paging parameters, names. Laravel reads the first
// 1,000 matches of a semantic or hybrid search on an engine that can't rank
// them as the database engine does, and pages them itself, so the engine's
// paging parameters don't apply to such a search.
func PagingOption(engine string, options map[string]any, names ...string) error {
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if slices.Contains(names, name) {
			return fmt.Errorf("search: Options sets `%s`, which doesn't apply to a semantic or hybrid search on %s, because Laravel reads the search's first 1,000 matches and pages them itself; use Limit or Paginate instead", name, engine)
		}
	}

	return nil
}

// Hits are what an engine found.
type Hits struct {
	// Keys are the keys of the matching documents in the engine's order, as
	// text, such as "1042". Laravel converts them to the model's key type.
	Keys []string
	// Total is the number of documents that match in all, when
	// Request.Count asks for it.
	Total int
	// Raw is the engine's response, which Builder.Raw returns.
	Raw map[string]any
}

// value returns v as an index stores it: a time as Unix seconds, an integer
// as an int64 or uint64, a float as a float64, a text marshaler as its text,
// a string or a bool as itself, and a nil pointer as nil.
func value(v any) any {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() == reflect.Slice && rv.IsNil() {
		return nil
	}
	switch v := rv.Interface().(type) {
	case time.Time:
		return v.Unix()
	case encoding.TextMarshaler:
		text, err := v.MarshalText()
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

// values returns each element of the slice v as [value] does.
func values(v any) []any {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return []any{value(v)}
	}
	all := make([]any, rv.Len())
	for i := range rv.Len() {
		all[i] = value(rv.Index(i).Interface())
	}

	return all
}

// document returns the document that the index holds for the model that m
// holds, whose tagged fields doc holds: m itself, or its document struct.
func (ix *Index) document(m, doc reflect.Value) Document {
	key := m.FieldByIndex(ix.Key.path).Interface()
	held := map[string]any{ix.Key.Column: value(key)}
	for _, f := range ix.Fields {
		held[f.Column] = value(doc.FieldByIndex(f.path).Interface())
	}

	return Document{Key: key, Values: held}
}
