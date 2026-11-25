package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// WhereBelongsTo keeps the models whose belongs_to or morph_to relationship
// refers to parent, such as the posts of a user or the comments on a post:
//
//	posts, err := model.Query[Post]().WhereBelongsTo("user", &user).Get(ctx)
//	comments, err := model.Query[Comment]().WhereBelongsTo("commentable", &post).Get(ctx)
//
// parent is a pointer to a model. Through a morph_to relationship, the
// condition compares the type column with parent's morph name too, so a
// video with the post's ID doesn't match. It panics when the relationship
// is of another kind, or parent isn't the model it refers to.
func (b *Builder[T]) WhereBelongsTo(relation string, parent any) *Builder[T] {
	return b.with(b.query.WhereGroup(b.schema.belongsTo(relation, parent, "WhereBelongsTo")))
}

// OrWhereBelongsTo keeps the models that [Builder.WhereBelongsTo] keeps,
// joined to the conditions before it with or.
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
		owner := related.keyField(k.remote[len(related.table)+1:], r).Value(v.Elem()).Interface()

		return func(q *db.Query) *db.Query { return q.Where(s.table+"."+k.local, "=", owner) }
	case morphTo:
		if !reflect.PointerTo(t).Implements(r.related) {
			panic(fmt.Sprintf("model: %s's %s refers to a %s, which *%s doesn't implement", s.name, relation, r.related, t))
		}
		typ, key := s.morphColumns(r)
		value := schemaFor(t).keyOf(v.Elem())

		return func(q *db.Query) *db.Query {
			return q.Where(s.table+"."+typ.Column, "=", morphNameOf(t)).Where(s.table+"."+key.Column, "=", value)
		}
	}

	panic(fmt.Sprintf("model: %s keeps models by a belongs_to or morph_to relationship, but %s's %s is %s: query the related models with model.Related", method, s.name, relation, r.kind))
}

// OrHas keeps the models that [Builder.Has] keeps, joined to the conditions
// before it with or.
func (b *Builder[T]) OrHas(relation string) *Builder[T] {
	path, _ := b.schema.path(relation)

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query { return b.schema.has(q, path, true, nil, nil) }))
}

// OrDoesntHave keeps the models that [Builder.DoesntHave] keeps, joined to
// the conditions before it with or.
func (b *Builder[T]) OrDoesntHave(relation string) *Builder[T] {
	path, _ := b.schema.path(relation)

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query { return b.schema.has(q, path, false, nil, nil) }))
}

// OrWhereHas keeps the models that [Builder.WhereHas] keeps, joined to the
// conditions before it with or, such as the users with a popular post or a
// laravel.com address:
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

// OrWhereDoesntHave keeps the models that [Builder.WhereDoesntHave] keeps,
// joined to the conditions before it with or.
func (b *Builder[T]) OrWhereDoesntHave[R any](relation string, query func(*Builder[R]) *Builder[R]) *Builder[T] {
	path, _ := b.schema.path(relation)
	checkRelated[R](b.schema, relation, "OrWhereDoesntHave")

	return b.with(b.query.OrWhereGroup(func(q *db.Query) *db.Query {
		return b.schema.has(q, path, false, constrain(query), reflect.TypeFor[R]())
	}))
}

// FindMany returns the models whose IDs are keys, in the query's order, and
// skips a key with no row:
//
//	posts, err := model.Query[Post]().FindMany(ctx, form.PostIDs)
func (b *Builder[T]) FindMany(ctx context.Context, keys any) ([]T, error) {
	return b.WhereIn(b.schema.key.Column, keys).Get(ctx)
}

// FindMany returns the models of type T whose IDs are keys, as
// [Builder.FindMany] does.
func FindMany[T any](ctx context.Context, keys any) ([]T, error) {
	return Query[T]().FindMany(ctx, keys)
}
