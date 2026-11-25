package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// KeyField returns the ID field of the model type t, for code that knows a
// model only by its reflect.Type, such as the queue. It fails when t isn't
// a struct with an ID field, or holds a join row.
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

	return t.FieldByIndex(schemaFor(t).key.Index), nil
}

// FindAll reads the models of the model type t whose IDs are in keys, from
// ctx's connection, without their relationships, for code that knows a
// model only by its reflect.Type, such as the queue. It returns them as a []t in no
// particular order, without the keys that no row has.
func FindAll(ctx context.Context, t reflect.Type, keys []any) (reflect.Value, error) {
	s := schemaFor(t)
	models := reflect.New(reflect.SliceOf(t))
	err := db.Table(s.table).Select(s.table+".*").WhereIn(s.table+"."+s.key.Column, keys).Get(ctx, models.Interface())

	return models.Elem(), err
}

// WithoutRelations returns a copy of m, a model, with its relationship
// fields and the counts and aggregates that WithCount and the others fill
// set to their zero values, as a fresh read of its row holds it.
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
