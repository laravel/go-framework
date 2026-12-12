package model

import (
	"fmt"
	"reflect"
	"strings"

	"go.laravel.com/db"
)

// WhereBelongsTo filters models whose belongs_to or morph_to relationship
// points to parent, which must be a non-nil pointer to a model:
//
//	posts, err := model.Query[Post]().WhereBelongsTo(&user).Get(ctx)
//	comments, err := model.Query[Comment]().WhereBelongsTo(&post, "commentable").Get(ctx)
//
// For a morph_to relationship, WhereBelongsTo constrains both the morph type
// and key columns so another model type with the same ID cannot match.
// Pass the name last if more than one relationship accepts parent.
// WhereBelongsTo panics unless it can identify one compatible relationship.
func (b *Builder[T]) WhereBelongsTo(parent any, name ...string) *Builder[T] {
	return b.with(b.query.WhereGroup(b.schema.belongsTo(parent, name, "WhereBelongsTo")))
}

// OrWhereBelongsTo adds a [Builder.WhereBelongsTo] condition joined to
// preceding conditions with OR.
func (b *Builder[T]) OrWhereBelongsTo(parent any, name ...string) *Builder[T] {
	return b.with(b.query.OrWhereGroup(b.schema.belongsTo(parent, name, "OrWhereBelongsTo")))
}

// belongsTo returns the conditions that s's relationship refers to parent:
// that its foreign key holds parent's key, and for a morph_to
// relationship, that its type column holds parent's morph name.
func (s *schema) belongsTo(parent any, name []string, method string) func(*db.Query) *db.Query {
	v := reflect.ValueOf(parent)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("model: %s takes a non-nil pointer to a parent model, but was given %T", method, parent))
	}
	t := v.Elem().Type()
	r := s.parentRelation(t, name, method)
	relation := r.name

	switch r.kind {
	case belongsTo:
		if t != r.related {
			panic(fmt.Sprintf("model: %s's %s refers to a %s, not a %s", s.name, relation, r.related, t))
		}
		related := schemaFor(t)
		k := r.keys(s, related)
		owner, ok := keyValue(related.keyField(strings.TrimPrefix(k.remote, related.table+"."), r).Value(v.Elem()))
		if !ok {
			return func(q *db.Query) *db.Query { return q.WhereRaw("1 = 0") }
		}

		return func(q *db.Query) *db.Query { return q.Where(s.table+"."+k.local, "=", owner) }
	case morphTo:
		if !reflect.PointerTo(t).Implements(r.related) {
			panic(fmt.Sprintf("model: %s's %s refers to a %s, which *%s doesn't implement", s.name, relation, r.related, t))
		}
		typ, key := s.morphColumns(r)
		value, ok := keyValue(schemaFor(t).key.Value(v.Elem()))
		if !ok {
			return func(q *db.Query) *db.Query { return q.WhereRaw("1 = 0") }
		}

		return func(q *db.Query) *db.Query {
			return q.Where(s.table+"."+typ.Column, "=", morphNameOf(t)).Where(s.table+"."+key.Column, "=", value)
		}
	}

	panic(fmt.Sprintf("model: %s keeps models by a belongs_to or morph_to relationship, but %s's %s is %s: query the related models with model.Related", method, s.name, relation, r.kind))
}
