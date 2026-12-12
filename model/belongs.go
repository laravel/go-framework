package model

import (
	"fmt"
	"reflect"
	"strings"

	"go.laravel.com/db"
)

// WhereBelongsTo filters models whose belongs_to or morph_to relationship
// points to parent, which must be a non-nil pointer to a model. Without a
// relationship name, WhereBelongsTo uses the model's one belongs_to
// relationship to parent's type:
//
//	servers, err := model.Query[Server]().WhereBelongsTo(&workspace).Get(ctx)
//	posts, err := model.Query[Post]().WhereBelongsTo(&user, "author").Get(ctx)
//	comments, err := model.Query[Comment]().WhereBelongsTo(&post, "commentable").Get(ctx)
//
// For a morph_to relationship, which must be named, WhereBelongsTo
// constrains both the morph type and key columns so another model type with
// the same ID cannot match. WhereBelongsTo panics if it can't infer the
// relationship, if relation is not belongs_to or morph_to, or if parent does
// not match the relationship type.
func (b *Builder[T]) WhereBelongsTo(parent any, relation ...string) *Builder[T] {
	return b.with(b.query.WhereGroup(b.schema.belongsTo(parent, relation, "WhereBelongsTo")))
}

// OrWhereBelongsTo adds a [Builder.WhereBelongsTo] condition joined to
// preceding conditions with OR.
func (b *Builder[T]) OrWhereBelongsTo(parent any, relation ...string) *Builder[T] {
	return b.with(b.query.OrWhereGroup(b.schema.belongsTo(parent, relation, "OrWhereBelongsTo")))
}

// belongsTo returns the conditions that s's relationship refers to parent:
// that its foreign key holds parent's key, and for a morph_to
// relationship, that its type column holds parent's morph name. With no
// name, the relationship is s's one belongs_to relationship to parent's type.
func (s *schema) belongsTo(parent any, names []string, method string) func(*db.Query) *db.Query {
	if len(names) > 1 {
		panic(fmt.Sprintf("model: %s takes at most one relationship name, not %q", method, names))
	}
	v := reflect.ValueOf(parent)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		if len(names) == 0 {
			panic(fmt.Sprintf("model: %s takes a pointer to the model that %s belongs to, not %T", method, s.name, parent))
		}
		panic(fmt.Sprintf("model: %s takes a pointer to the model that %s's %s refers to, not %T", method, s.name, names[0], parent))
	}
	t := v.Elem().Type()

	var r *relation
	if len(names) == 0 {
		r = s.belongsToOf(t, method)
	} else {
		r = s.relation(names[0])
	}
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

// belongsToOf returns s's one belongs_to relationship to t, as Laravel's
// whereBelongsTo infers it from the parent's class.
func (s *schema) belongsToOf(t reflect.Type, method string) *relation {
	var found []*relation
	for _, r := range s.relations {
		if r.kind == belongsTo && r.related == t {
			found = append(found, r)
		}
	}

	switch len(found) {
	case 1:
		return found[0]
	case 0:
		panic(fmt.Sprintf("model: %s has no belongs_to relationship to a %s: add a field such as %s *%s `model:\"belongs_to\"`, or pass %s the relationship's name", s.name, t, t.Name(), t.Name(), method))
	}
	names := make([]string, len(found))
	for i, r := range found {
		names[i] = r.name
	}
	panic(fmt.Sprintf("model: %s has several belongs_to relationships to a %s (%s), so pass %s one of their names, as in %s(&parent, %q)", s.name, t, strings.Join(names, ", "), method, method, names[0]))
}
