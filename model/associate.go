package model

import (
	"fmt"
	"reflect"
	"strings"
)

// Associate sets m's belongs_to or morph_to foreign key (and morph type for
// morph_to) from parent and stores a copy of parent in m's relationship field
// without writing to the database:
//
//	model.Associate(&post, &user)
//	err := model.Create(ctx, &post)
//
// Pass the relationship name last if more than one accepts the parent:
//
//	model.Associate(&post, &user, "editor")
//
// For a morph_to relationship, pass any model (value or pointer) whose pointer
// implements the relationship interface:
//
//	model.Associate(&comment, &video, "commentable")
//
// Associate panics unless it can identify one compatible parent relationship.
func Associate[T any](m *T, parent any, name ...string) {
	s := writeSchema[T]("Associate")
	p := reflect.Indirect(reflect.ValueOf(parent))
	if p.Kind() != reflect.Struct {
		panic(fmt.Sprintf("model: Associate takes a model or a non-nil pointer to a model, but was given %T", parent))
	}
	r := s.parentRelation(p.Type(), name, "model.Associate")
	r.checkParent(s, "Associate")
	if r.kind == morphTo {
		if !r.acceptsParent(p.Type()) {
			panic(fmt.Sprintf("model: %s's %s holds a %s, but Associate was given a %T, which doesn't implement it", s.name, r.name, r.related, parent))
		}
		s.associateMorph(reflect.ValueOf(m).Elem(), r, p)
		return
	}
	related := schemaFor(r.related)
	if p.Type() != related.model {
		panic(fmt.Sprintf("model: %s's %s is a %s, but Associate was given a %s", s.name, r.name, related.model, reflect.TypeOf(parent)))
	}

	v := reflect.ValueOf(m).Elem()
	k := r.keys(s, related)
	owner := related.keyField(strings.TrimPrefix(k.remote, related.table+"."), r).Value(p)
	for owner.Kind() == reflect.Pointer && !owner.IsNil() {
		owner = owner.Elem()
	}
	foreign := s.keyField(k.local, r).Value(v)
	foreign.SetZero()
	if owner.Kind() != reflect.Pointer {
		if err := assign(foreign, owner.Interface()); err != nil {
			panic(fmt.Sprintf("model: Associate sets %s.%s to the %s's key: %v", s.name, k.local, related.name, err))
		}
	}
	copied := reflect.New(related.model)
	copied.Elem().Set(p)
	s.setRelation(v, r, copied)
}

// Associated reports whether m's belongs_to or morph_to relationship currently
// has a non-zero, non-NULL foreign key value. Associated panics if relation is
// not a belongs_to or morph_to relationship on T.
func Associated[T any](m *T, relation string) bool {
	s := writeSchema[T]("Associated")
	r := s.relation(relation)
	r.checkParent(s, "Associated")
	var column field
	if r.kind == morphTo {
		_, column = s.morphColumns(r)
	} else {
		column = s.keyField(r.keys(s, schemaFor(r.related)).local, r)
	}
	key, ok := keyValue(column.Value(reflect.ValueOf(m).Elem()))

	return ok && !reflect.ValueOf(key).IsZero()
}

// Relate sets related's foreign key (and morph type for morph_one or
// morph_many) from m's local key in memory without saving related:
//
//	err := model.Relate(&post, &comment)
//
// If several writable relationships hold R, name one explicitly:
//
//	err := model.Relate(&post, &comment, "comments")
//
// For join-table relationships (belongs_to_many, morph_to_many, and
// morphed_by_many), Relate is a no-op because the link lives in the join
// table. Relate returns an error if m's local key is NULL, and panics if
// it can't identify one writable relationship to R.
func Relate[T, R any](m *T, related *R, name ...string) error {
	s := writeSchema[T]("Relate")
	r := s.childRelation(reflect.TypeFor[R](), name, "model.Relate")
	if r.kind == belongsTo || r.kind == morphTo {
		panic(fmt.Sprintf("model: Relate sets a foreign key that refers to the %s, but %s's %s is the %s's own foreign key: use Associate", s.name, s.name, r.name, s.name))
	}
	r.readOnly(s, "Relate")
	target := schemaFor(r.related)
	if reflect.TypeFor[R]() != target.model {
		panic(fmt.Sprintf("model: %s's %s are %s models, but Relate was given a %s", s.name, r.name, target.model, reflect.TypeFor[R]()))
	}
	if r.kind.joined() {
		return nil
	}
	relate, err := relater[R](s, r, target, reflect.ValueOf(m).Elem(), "Relate")
	if err != nil {
		return err
	}

	return relate(related)
}

func (r *relation) checkParent(s *schema, operation string) {
	if r.kind != belongsTo && r.kind != morphTo {
		panic(fmt.Sprintf("model: %s reads a foreign key of the %s, but %s's %s is a %s relationship, not belongs_to or morph_to", operation, s.name, s.name, r.name, r.kind))
	}
}
