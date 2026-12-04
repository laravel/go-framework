package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
	"go.laravel.com/internal/hooks"
)

// KeyField returns the ID struct field of model type t for reflection-based
// callers such as the queue serializer. Its Index is the field's path from t,
// so it reaches an ID in an embedded struct. It returns an error if t is not
// a struct with an ID field or if t is a join-row wrapper struct.
func KeyField(t reflect.Type) (reflect.StructField, error) {
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, fmt.Errorf("model: a model is a struct with an ID field, but %s is a %s", t, t.Kind())
	}
	if holdsJoinRow(t) {
		return reflect.StructField{}, fmt.Errorf("model: %s holds a join row, so it isn't a model of its own", t)
	}
	if _, ok := t.FieldByName("ID"); !ok {
		return reflect.StructField{}, fmt.Errorf("model: a model's key is its ID field, but %s has no ID field", t)
	}

	path := schemaFor(t).key.Index
	field := t.FieldByIndex(path)
	field.Index = path

	return field, nil
}

// FindAll loads all rows of model type t whose primary keys are in keys from
// ctx's database connection without eager-loading relationships, returning a
// reflect.Value holding []t in database order and skipping missing keys.
func FindAll(ctx context.Context, t reflect.Type, keys []any) (reflect.Value, error) {
	s := schemaFor(t)
	models := reflect.New(reflect.SliceOf(t))
	err := db.Table(s.table).Select(s.table+".*").WhereIn(s.table+"."+s.key.Column, keys).GetInto(ctx, models.Interface())

	return models.Elem(), err
}

// NamedScope returns a function that adds the clauses of model type t's
// scope method called name to a query of t's table, for reflection-based
// callers such as a package that reads a scope's name from a struct tag. The method is a
// scope that takes and returns a *Builder of the model:
//
//	func (Post) Published(q *model.Builder[Post]) *model.Builder[Post] {
//		return q.WhereNotNull("published_at")
//	}
//
//	published, err := model.NamedScope(reflect.TypeFor[Post](), "Published")
//	count, err := published(db.Table("posts")).Count(ctx)
//
// t may also be a belongs_to_many element type that embeds the model and
// holds a join row, whose methods include the model's.
//
// The function wraps the method's conditions in parentheses, as
// [Builder.Scope] does, so an OrWhere inside it can't widen the query. It
// keeps the joins, orders, and limits that the method adds, but not what a
// Builder holds outside its query: eager loads from With, aggregates from
// WithCount, and a connection from On. The method names columns with the
// model's table, so apply the function to a query of that table, not of an
// alias. The method runs each time the function is applied, so a mistake
// inside it, such as a column the model doesn't have, panics then.
//
// NamedScope returns an error if t isn't a model or has no method called
// name, on a value or pointer receiver, that takes and returns a *Builder
// of the model. It panics, as [Query] does, if t is a join-row element type
// that's declared wrongly. Any such method resolves, so check names that
// come from input against the scopes you allow.
//
// Unlike Laravel's callNamedScope, NamedScope takes no parameters: a scope
// with parameters is a function that returns one, such as By(userID), which
// isn't a method that a name can find.
func NamedScope(t reflect.Type, name string) (func(q *db.Query) *db.Query, error) {
	of := t
	if t.Kind() == reflect.Struct && holdsJoinRow(t) {
		embedded, _, _ := elementOf(t)
		of = embedded.Type
	}
	if _, err := KeyField(of); err != nil {
		return nil, err
	}
	s := schemaFor(t)
	scope, ok := scopeOf(t, s, name)
	if !ok {
		return nil, fmt.Errorf("model: %s has no method func (%[1]s) %[2]s(q *model.Builder[%[3]s]) *model.Builder[%[3]s]", t, name, s.model)
	}

	return scope, nil
}

func init() {
	hooks.ModelRows = func(ctx context.Context, t reflect.Type, name, column string, keys []any) (reflect.Value, error) {
		s := schemaFor(t)
		method := reflect.New(t).MethodByName(name)
		b := reflect.New(method.Type().In(0).Elem()).Interface().(scopeBuilder)
		b.start(db.Table(s.table).Select(s.table + ".*"))

		return method.Call([]reflect.Value{reflect.ValueOf(b)})[0].Interface().(scopeBuilder).rows(ctx, column, keys)
	}
}

// WithoutRelations returns a copy of model m with all relationship fields and
// aggregate fields (counts, sums, averages, mins, maxes, and exists flags)
// reset to their zero values.
func WithoutRelations(m reflect.Value) reflect.Value {
	copied := reflect.New(m.Type()).Elem()
	copied.Set(m)
	for _, r := range schemaFor(m.Type()).relations {
		copied.FieldByIndex(r.index).SetZero()
		for _, a := range r.aggregates {
			copied.FieldByIndex(a.index).SetZero()
		}
	}

	return copied
}
