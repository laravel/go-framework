// Package model reads and writes rows as Go structs. A model is a plain
// struct with an ID field, and its table is its type's name in snake case,
// made plural, so BlogPost is blog_posts. A TableName method names another
// table. Its columns are its fields, as the db package maps them.
//
//	type Post struct {
//		ID          int64      `json:"id"`
//		Title       string     `json:"title"`
//		Votes       int64      `json:"votes" db:",default"`
//		PublishedAt *time.Time `json:"published_at"`
//		CreatedAt   time.Time  `json:"created_at"`
//		UpdatedAt   time.Time  `json:"updated_at"`
//	}
//
//	posts, err := model.Query[Post]().Where("votes", ">", 100).Latest("published_at").Get(ctx)
//	post, err := model.Find[Post](ctx, r.PathValue("post"))
//	err = model.Create(ctx, &post)
//	err = model.Update(ctx, &post, db.Values{"title": form.Title})
//
// Each function and query runs on the database that its ctx carries, so
// inside db.Transaction it joins the transaction. [Builder.On] runs a query
// on a connection you hold instead. A missing row is a [*db.NotFoundError],
// which responds with a 404.
//
// A field tagged model:"belongs_to", "has_one", "has_many", or
// "belongs_to_many" is a relationship, not a column. A query loads it with
// [Builder.With]:
//
//	type Post struct {
//		// ...
//		User     *User     `json:"user,omitzero" model:"belongs_to"`
//		Comments []Comment `json:"comments,omitzero" model:"has_many"`
//	}
//
//	posts, err := model.Query[Post]().With("user", "comments.user").Get(ctx)
//
// A belongs_to_many relationship may hold each related model with its row
// of the join table, in an element type that embeds the model and has a
// field tagged model:"join" for the join table's columns:
//
//	type PostTag struct {
//		Tag
//		Join struct {
//			Pinned bool `json:"pinned"`
//		} `json:"join" model:"join"`
//	}
//
//	tags, err := model.Related[PostTag](&post, "tags").Where("post_tag.pinned", "=", true).Get(ctx)
//
// A polymorphic relationship refers to models of several types. A field
// tagged model:"morph_to" holds an interface that those models implement,
// and reads the type and key columns named after it. The application lists
// the models in laravel.Options.Morphs. The other side is a morph_one or
// morph_many field that names it, and a join table links models through
// morph_to_many and morphed_by_many fields:
//
//	type Comment struct {
//		ID              int64
//		CommentableType string
//		CommentableID   int64
//		Commentable     Commentable `model:"morph_to"`
//	}
//
//	Comments []Comment `model:"morph_many,name=commentable"`
//
// The name option of a morph_one or morph_many field must be a morph_to
// relationship of the related model whose interface the parent
// implements. Otherwise using the relationship panics.
//
// A relationship's keys and join table follow conventions, such as user_id
// for a belongs_to field named User. Options after the kind, as in
// model:"belongs_to,foreign_key=author_id", name others:
//
//   - belongs_to: foreign_key, owner_key
//   - has_one and has_many: foreign_key, local_key
//   - belongs_to_many: table, parent_column, related_column
//   - morph_one and morph_many: name, local_key
//   - morph_to_many: name, table, related_column
//   - morphed_by_many: name, table, parent_column
//
// A has_one_through or has_many_through field reaches its models through
// another model, by the relationships its through option names, as in
// model:"has_many_through,through=environments.deployments".
//
// Every kind but morph_to takes scope, which names a method of the related
// model that keeps the rows the relationship holds, as in
// model:"has_many,scope=Published" with func (Post) Published(q
// *Builder[Post]) *Builder[Post]. A has_one, morph_one, or has_one_through
// field takes of_many, which picks one of many related rows: latest,
// oldest, max:column, or min:column, as in model:"has_one,of_many=latest".
package model

import (
	"context"
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
)

// schema is what the package knows about a model type, or about an element
// type that embeds a model and holds its join row, such as UserRole. An
// element type's fields and relations are the model's, at their index in
// the element.
type schema struct {
	name   string
	table  string
	fields []field
	key    field
	// createdAt and updatedAt are the timestamp fields, or nil.
	createdAt, updatedAt *field
	relations            []*relation
	// embeds are the fields tagged db:",embed", which span several columns.
	embeds []embed
	// model is the model's type: the type itself, or the model an element
	// type embeds.
	model reflect.Type
	// join is an element type's join row, or nil for a model.
	join *joinRow
	// routeColumn is the column a RouteKeyName method names, or "" for the
	// ID.
	routeColumn string
}

// A joinRow is the field of an element type, tagged model:"join", that
// holds the join table's columns, such as UserRole's Join Membership.
type joinRow struct {
	index []int
	// fields are its columns, with indexes into the join row's struct.
	fields []field
}

type field struct {
	db.Field
	typ reflect.Type
	// fallback marks a db:",default" field, which an insert leaves out when
	// it's zero so the column's default applies.
	fallback bool
}

var timeType = reflect.TypeFor[time.Time]()

// schemaOf reads T's fields. It panics when T isn't a struct with an ID
// field, since that's a mistake in the program.
func schemaOf[T any]() *schema {
	return schemaFor(reflect.TypeFor[T]())
}

// schemas holds each type's schema once it's read. A schema depends only
// on its Go type, and nothing changes it once it's read, so every
// application in the process shares it, as encoding/json shares its
// encoders.
var schemas sync.Map

// schemaFor returns the schema of the model type t, as schemaOf does.
func schemaFor(t reflect.Type) *schema {
	if s, ok := schemas.Load(t); ok {
		return s.(*schema)
	}
	s, _ := schemas.LoadOrStore(t, readSchema(t))

	return s.(*schema)
}

// readSchema reads the fields of the model type t.
func readSchema(t reflect.Type) *schema {
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("model: a model is a struct with an ID field, but %s is a %s", t, t.Kind()))
	}

	s := &schema{name: t.Name(), table: db.TableName(t.Name()), model: t}
	embedded, join, isElement := elementOf(t)
	if isElement {
		s.name, s.table, s.model = embedded.Type.Name(), db.TableName(embedded.Type.Name()), embedded.Type
		s.join = &joinRow{index: join.Index}
		for _, f := range db.Fields(join.Type) {
			s.join.fields = append(s.join.fields, field{Field: f, typ: join.Type.FieldByIndex(f.Index).Type})
		}
	}
	checkHooks(t)
	if named, ok := reflect.New(t).Interface().(interface{ TableName() string }); ok {
		s.table = named.TableName()
	}

	s.embeds = embedsOf(t)
	id, hasID := t.FieldByName("ID")
	for _, f := range db.Fields(t) {
		structField := t.FieldByIndex(f.Index)
		_, options, _ := strings.Cut(structField.Tag.Get("db"), ",")
		field := field{Field: f, typ: structField.Type, fallback: slices.Contains(strings.Split(options, ","), "default")}
		s.fields = append(s.fields, field)

		switch {
		case hasID && slices.Equal(f.Index, id.Index):
			s.key = field
		case (f.Column == "created_at" || f.Column == "updated_at") && (field.typ == timeType || field.typ == reflect.PointerTo(timeType)):
			if f.Column == "created_at" {
				s.createdAt = &field
			} else {
				s.updatedAt = &field
			}
		}
	}
	if s.key.Index == nil {
		panic(fmt.Sprintf("model: a model's key is its ID field, but %s has no ID column", t))
	}
	s.routeColumn = routeColumn(t, s)
	if !isElement {
		s.relations = relationsOf(t)
		return s
	}
	for _, r := range relationsOf(embedded.Type) {
		promoted := *r
		promoted.index = slices.Concat(embedded.Index, r.index)
		promoted.aggregates = nil
		for _, a := range r.aggregates {
			a.index = slices.Concat(embedded.Index, a.index)
			promoted.aggregates = append(promoted.aggregates, a)
		}
		s.relations = append(s.relations, &promoted)
	}

	return s
}

// elementOf returns the model that t embeds and t's join row, when t is an
// element type of a belongs_to_many relationship that holds each related
// model with its join row:
//
//	type UserRole struct {
//		Role
//		Join Membership `json:"join" model:"join"`
//	}
//
// It panics when t has a join row but isn't shaped like this.
func elementOf(t reflect.Type) (embedded, join reflect.StructField, ok bool) {
	if !holdsJoinRow(t) {
		return embedded, join, false
	}
	for i := range t.NumField() {
		switch f := t.Field(i); {
		case f.Tag.Get("model") == "join" && f.Type.Kind() == reflect.Struct:
			join = f
		case f.Anonymous && f.Type.Kind() == reflect.Struct && f.IsExported():
			embedded = f
		}
	}
	if t.NumField() != 2 || embedded.Type == nil || join.Type == nil {
		panic(fmt.Sprintf("model: %s holds a join row, so it embeds the related model and has one other field, a struct tagged model:\"join\", as in struct { Role; Join Membership `model:\"join\"` }", t))
	}

	return embedded, join, true
}

// holdsJoinRow reports whether the struct t has a field tagged model:"join".
func holdsJoinRow(t reflect.Type) bool {
	for i := range t.NumField() {
		if t.Field(i).Tag.Get("model") == "join" {
			return true
		}
	}

	return false
}

// rowType returns the struct that a query of s's models, as values of t,
// scans each row into: t embedded, then the join row's columns, which the
// query selects as laravel_join_0 and on, then extra.
func (s *schema) rowType(t reflect.Type, extra ...reflect.StructField) reflect.Type {
	fields := []reflect.StructField{{Name: "Model", Type: t, Anonymous: true}}
	if s.join != nil {
		for i, f := range s.join.fields {
			fields = append(fields, reflect.StructField{Name: "LaravelJoin" + strconv.Itoa(i), Type: f.typ, Tag: reflect.StructTag(`db:"laravel_join_` + strconv.Itoa(i) + `"`)})
		}
	}

	return reflect.StructOf(append(fields, extra...))
}

// fromRow returns the model that row, a value of a rowType, holds, with its
// join row filled in.
func (s *schema) fromRow(row reflect.Value) reflect.Value {
	m := row.Field(0)
	if s.join != nil {
		join := m.FieldByIndex(s.join.index)
		for i, f := range s.join.fields {
			f.Value(join).Set(row.Field(1 + i))
		}
	}

	return m
}

// lookup returns the model's field for column, and false when it has
// none.
func (s *schema) lookup(column string) (field, bool) {
	i := slices.IndexFunc(s.fields, func(f field) bool { return f.Column == column })
	if i < 0 {
		return field{}, false
	}

	return s.fields[i], true
}

// field returns the model's field for column. It panics when column isn't
// one of the model's, naming the columns it has. Column names are part of
// the program, so a typo is a bug that the first test to run the query
// finds.
func (s *schema) field(column string) field {
	if f, ok := s.lookup(column); ok {
		return f
	}

	columns := make([]string, len(s.fields))
	for i, f := range s.fields {
		columns[i] = f.Column
	}
	panic(fmt.Sprintf("model: %s has no column %q: its columns are %s", s.name, column, strings.Join(columns, ", ")))
}

// column checks a column a read names and qualifies it with the table, so
// it stays unambiguous after a join. A column of another table, such as
// users.name, is left as it is. A JSON path, as in options->language, is
// checked by its column.
func (s *schema) column(column string) string {
	column, path, json := strings.Cut(column, "->")
	if json {
		path = "->" + path
	}
	table, name, qualified := strings.Cut(strings.TrimSpace(column), ".")
	if !qualified {
		name = table
	} else if table != s.table {
		return column + path
	}
	s.field(name)

	return s.table + "." + name + path
}

// jsonColumn returns the column that a write names: the JSON column of a
// path to one of its keys, as in options->theme, or column itself.
func jsonColumn(column string) string {
	column, _, _ = strings.Cut(column, "->")

	return column
}

// parseKey converts a key from a URL to the type of the ID field. It
// reports false when the key doesn't parse, so it can match no row.
func (s *schema) parseKey(key string) (any, bool) {
	return parse(s.key.typ, key)
}

// parse converts text from a URL to a value of type t, as a column's field
// holds it. It reports false when the text doesn't parse.
func parse(t reflect.Type, key string) (any, bool) {
	ptr := reflect.New(t)
	if text, ok := ptr.Interface().(encoding.TextUnmarshaler); ok {
		err := text.UnmarshalText([]byte(key))
		return ptr.Elem().Interface(), err == nil
	}

	v := ptr.Elem()
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(key, 10, v.Type().Bits())
		v.SetInt(n)
		return v.Interface(), err == nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(key, 10, v.Type().Bits())
		v.SetUint(n)
		return v.Interface(), err == nil
	case reflect.String:
		v.SetString(key)
		return v.Interface(), true
	}

	return key, true
}

// keyOf returns the model's ID.
func (s *schema) keyOf(v reflect.Value) any {
	return s.key.Value(v).Interface()
}

// stampTime is the time a write stamps: now, in UTC, truncated to the
// database's time precision, so the model holds the time the row stores.
func stampTime(ctx context.Context) time.Time {
	return scope.Now(ctx).UTC().Truncate(db.From(ctx).TimePrecision())
}

// stamp sets a timestamp field to at. With onlyZero, it keeps a time the
// field already has, so an import can keep the original times.
func stamp(v reflect.Value, f *field, at time.Time, onlyZero bool) {
	if f == nil {
		return
	}
	target := f.Value(v)
	if onlyZero && !target.IsZero() {
		return
	}
	if f.typ == timeType {
		target.Set(reflect.ValueOf(at))
	} else {
		target.Set(reflect.ValueOf(&at))
	}
}
