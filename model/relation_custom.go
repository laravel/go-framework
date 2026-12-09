package model

import (
	"fmt"
	"reflect"
	"slices"
	"sync"

	"go.laravel.com/db"
)

// Relationship finds the rows of a relationship that a package defines,
// such as one through three tables. Register it with [CustomMany] or
// [CustomOne], and tag its field model:"custom". Eager loading, Related,
// Has, and the aggregates then use it as they do a built-in relationship.
type Relationship interface {
	// Query returns a query of the related rows, joined so that the remote
	// side of Keys can be selected.
	Query() *db.Query
	// Keys returns the parent's column and the expression on Query that
	// holds the same value, such as "id" and "users.country_id".
	Keys() (local, remote string)
}

// Hop is a relationship as a custom one sees it, to build on.
type Hop interface {
	Relationship
	// Tables returns the parent model's table and the related model's.
	Tables() (parent, related string)
}

// CustomMany registers rel as the relationship that field selects, a field
// of type []R tagged model:"custom", and returns it.
func CustomMany[T, R any](field func(m *T) *[]R, rel Relationship) Rel[T, R] {
	register(field, rel)

	return Many(field)
}

// CustomOne registers rel as the relationship that field selects, a field
// of type *R tagged model:"custom", and returns it.
func CustomOne[T, R any](field func(m *T) **R, rel Relationship) Rel[T, R] {
	register(field, rel)

	return One(field)
}

type customField struct {
	model reflect.Type
	index string
}

var customs sync.Map // customField to Relationship

// register finds field's index without reading T's schema, since it runs
// while package variables initialize.
func register[T, F any](field func(m *T) *F, rel Relationship) {
	m := new(T)
	target := reflect.ValueOf(field(m)).Pointer()
	v := reflect.ValueOf(m).Elem()
	for _, f := range reflect.VisibleFields(v.Type()) {
		if fv, err := v.FieldByIndexErr(f.Index); err == nil && fv.Addr().Pointer() == target {
			customs.Store(customField{v.Type(), fmt.Sprint(f.Index)}, rel)
			return
		}
	}
	panic(fmt.Sprintf("model: the selector given to model.CustomMany or model.CustomOne returns no field of %s", v.Type()))
}

func customAt(t reflect.Type, index []int) Relationship {
	rel, ok := customs.Load(customField{t, fmt.Sprint(slices.Clone(index))})
	if !ok {
		panic(fmt.Sprintf("model: %s.%s is tagged model:\"custom\", but no relationship is registered for it: register one with model.CustomMany or model.CustomOne", t.Name(), t.FieldByIndex(index).Name))
	}

	return rel.(Relationship)
}

// Query returns a query of the related rows.
func (r Rel[T, R]) Query() *db.Query {
	s, rel, related := r.resolve()

	return rel.rows(s, related, nil)
}

// Keys returns the parent's column and the remote expression on Query.
func (r Rel[T, R]) Keys() (local, remote string) {
	s, rel, related := r.resolve()
	k := rel.keys(s, related)

	return k.local, k.remote
}

// Tables returns the parent model's table and the related model's.
func (r Rel[T, R]) Tables() (parent, related string) {
	s, _, rs := r.resolve()

	return s.table, rs.table
}

func (r Rel[T, R]) resolve() (*schema, *relation, *schema) {
	s := schemaOf[T]()
	rel := s.relation(r.Name())

	return s, rel, schemaFor(rel.related)
}

// Hops returns the relationships the path goes through, in order.
func (p Path[T, R]) Hops() []Hop { return slices.Clone(p.hops) }
