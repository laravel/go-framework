package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// WhereBelongsTo filters models whose belongs_to or morph_to relationship
// points to parent, which must be a non-nil pointer to a model:
//
//	posts, err := model.Query[Post]().WhereBelongsTo("user", &user).Get(ctx)
//	comments, err := model.Query[Comment]().WhereBelongsTo("commentable", &post).Get(ctx)
//
// For a morph_to relationship, WhereBelongsTo constrains both the morph type
// and key columns so another model type with the same ID cannot match.
// WhereBelongsTo panics if relation is not belongs_to or morph_to, or if
// parent does not match the relationship type.
func (b *Builder[T]) WhereBelongsTo(relation string, parent any) *Builder[T] {
	return b.with(b.query.WhereGroup(b.schema.belongsTo(relation, parent, "WhereBelongsTo")))
}

// OrWhereBelongsTo adds a [Builder.WhereBelongsTo] condition joined to
// preceding conditions with OR.
func (b *Builder[T]) OrWhereBelongsTo(relation string, parent any) *Builder[T] {
	return b.with(b.query.OrWhereGroup(b.schema.belongsTo(relation, parent, "OrWhereBelongsTo")))
}

// belongsTo returns the conditions that s's relationship refers to parent:
// that its foreign key holds parent's key, and for a morph_to
// relationship, that its type column holds parent's morph name.
func (s *schema) belongsTo(relation string, parent any, method string) func(*db.Query) *db.Query {
	r := s.relation(relation)
	v := reflect.ValueOf(parent)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("model: %s takes a pointer to the model that %s's %s refers to, not %T", method, s.name, relation, parent))
	}
	t := v.Elem().Type()

	switch r.kind {
	case belongsTo:
		if t != r.related {
			panic(fmt.Sprintf("model: %s's %s refers to a %s, not a %s", s.name, relation, r.related, t))
		}
		related := schemaFor(t)
		k := r.keys(s, related)
		owner, ok := keyValue(related.keyField(k.remote[len(related.table)+1:], r).Value(v.Elem()))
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

// OrHas adds a [Builder.Has] condition joined to preceding conditions with OR.
func (b *Builder[T]) OrHas(relation string) *Builder[T] {
	path, _ := b.schema.path(relation)

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query { return b.schema.has(q, path, true, nil, nil) }))
}

// OrDoesntHave adds a [Builder.DoesntHave] condition joined to preceding
// conditions with OR.
func (b *Builder[T]) OrDoesntHave(relation string) *Builder[T] {
	path, _ := b.schema.path(relation)

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query { return b.schema.has(q, path, false, nil, nil) }))
}

// OrWhereHas adds a [Builder.WhereHas] condition joined to preceding
// conditions with OR:
//
//	users, err := model.Query[User]().
//		WhereLike("email", "%@laravel.com", false).
//		OrWhereHas("posts", func(q *model.Builder[Post]) *model.Builder[Post] {
//			return q.Where("votes", ">", 100)
//		}).
//		Get(ctx)
func (b *Builder[T]) OrWhereHas[R any](relation string, query func(*Builder[R]) *Builder[R]) *Builder[T] {
	path, _ := b.schema.path(relation)
	checkRelated[R](b.schema, relation, "OrWhereHas")

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query {
		return b.schema.has(q, path, true, constrain(query), reflect.TypeFor[R]())
	}))
}

// OrWhereDoesntHave adds a [Builder.WhereDoesntHave] condition joined to
// preceding conditions with OR.
func (b *Builder[T]) OrWhereDoesntHave[R any](relation string, query func(*Builder[R]) *Builder[R]) *Builder[T] {
	path, _ := b.schema.path(relation)
	checkRelated[R](b.schema, relation, "OrWhereDoesntHave")

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query {
		return b.schema.has(q, path, false, constrain(query), reflect.TypeFor[R]())
	}))
}

// FindMany returns the models whose primary keys match keys, skipping any
// missing keys:
//
//	posts, err := model.Query[Post]().FindMany(ctx, form.PostIDs)
func (b *Builder[T]) FindMany(ctx context.Context, keys any) ([]T, error) {
	return b.WhereIn(b.schema.key.Column, keys).Get(ctx)
}

// FindMany returns the models of type T whose primary keys match keys, as
// described by [Builder.FindMany].
func FindMany[T any](ctx context.Context, keys any) ([]T, error) {
	return Query[T]().FindMany(ctx, keys)
}
