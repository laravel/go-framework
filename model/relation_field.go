package model

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
)

// Rel names one of T's relationships by its field, so the compiler checks
// that the field exists and that the relationship holds R. Declare one with
// [Many] or [One] next to the model:
//
//	var UserPosts = model.Many(func(u *User) *[]Post { return &u.Posts })
//
// and pass it where a relationship's name would go:
//
//	posts, err := model.RelatedTo(&user, models.UserPosts).Latest("id").Get(ctx)
type Rel[T, R any] struct {
	name *lazyName
}

// Relation is a relationship of T, whichever model it holds, as [Builder.WithRel]
// and [LoadRel] take several at once.
type Relation[T any] interface {
	// Name returns the relationship's name, as the functions that take a
	// string expect it.
	Name() string
	// of ties the relationship to T, so a relationship of another model
	// doesn't satisfy Relation[T].
	of(*T)
}

// Name returns the relationship's name.
func (r Rel[T, R]) Name() string { return r.name.get() }

func (Rel[T, R]) of(*T) {}

// Many returns the relationship that field selects, a has_many,
// belongs_to_many, morph_many, morph_to_many, morphed_by_many, or
// has_many_through field of type []R.
func Many[T, R any](field func(m *T) *[]R) Rel[T, R] {
	return Rel[T, R]{name: lazy(func() string { return relationAt(field) })}
}

// One returns the relationship that field selects, a belongs_to, has_one,
// morph_one, or has_one_through field of type *R.
func One[T, R any](field func(m *T) **R) Rel[T, R] {
	return Rel[T, R]{name: lazy(func() string { return relationAt(field) })}
}

// relationAt returns the name of the relationship whose field the selector
// returns a pointer to. It panics when the field isn't a relationship.
func relationAt[T, F any](field func(m *T) *F) string {
	m := new(T)
	target := reflect.ValueOf(field(m)).Pointer()
	v := reflect.ValueOf(m).Elem()
	s := schemaOf[T]()
	for _, r := range s.relations {
		if f, err := v.FieldByIndexErr(r.index); err == nil && f.Addr().Pointer() == target {
			return r.name
		}
	}
	panic(fmt.Sprintf("model: the selector given to model.Many or model.One returns a field of %s that isn't a relationship: tag the field such as model:\"has_many\"", s.name))
}

// RelatedTo is [Related] for a relationship that a [Rel] names, so R comes
// from the relationship instead of a type argument.
func RelatedTo[T, R any](m *T, rel Rel[T, R]) *Builder[R] {
	return Related[R](m, rel.Name())
}

// WithRel is [Builder.With] for relationships that [Rel] values name.
func (b *Builder[T]) WithRel(rels ...Relation[T]) *Builder[T] {
	return b.With(names(rels)...)
}

// HasRel is [Builder.Has] for a relationship or path that a [Rel] or [Path]
// names.
func (b *Builder[T]) HasRel(rel Relation[T]) *Builder[T] {
	return b.Has(rel.Name())
}

// WhereHasRel is [Builder.WhereHas] for a relationship that a [Rel] names,
// so query's model comes from the relationship instead of a type argument.
func (b *Builder[T]) WhereHasRel[R any](rel Rel[T, R], query func(*Builder[R]) *Builder[R]) *Builder[T] {
	return b.WhereHas(rel.Name(), query)
}

// WithCountRel is [Builder.WithCount] for relationships that [Rel] values
// name.
func (b *Builder[T]) WithCountRel(rels ...Relation[T]) *Builder[T] {
	return b.WithCount(names(rels)...)
}

// LoadRel is [Load] for relationships that [Rel] values name.
func LoadRel[T any](ctx context.Context, m *T, rels ...Relation[T]) error {
	return Load(ctx, m, names(rels)...)
}

func names[T any](rels []Relation[T]) []string {
	out := make([]string, len(rels))
	for i, r := range rels {
		out[i] = r.Name()
	}

	return out
}

// Path is a nested relationship of T that ends at R, such as a post's
// comments' users, for [Builder.WithRel] and [LoadRel]. Build one with
// [Rel.Then]:
//
//	model.Query[Post]().WithRel(PostComments.Then(CommentUser))
type Path[T, R any] struct {
	name *lazyName
	hops []Hop
}

// Name returns the dotted name, such as comments.user.
func (p Path[T, R]) Name() string { return p.name.get() }

func (Path[T, R]) of(*T) {}

// Then returns the path through r and then next, a relationship of the
// model r holds.
func (r Rel[T, M]) Then[R any](next Rel[M, R]) Path[T, R] {
	return Path[T, R]{name: lazy(func() string { return r.Name() + "." + next.Name() }), hops: []Hop{r, next}}
}

// Then returns the path through p and then next, a relationship of the
// model p ends at.
func (p Path[T, M]) Then[R any](next Rel[M, R]) Path[T, R] {
	return Path[T, R]{name: lazy(func() string { return p.Name() + "." + next.Name() }), hops: append(slices.Clone(p.hops), next)}
}

// lazyName resolves a relationship's name on first use, since reading a
// model's schema while package variables initialize could find it
// incomplete. A pointer keeps Rel and Path comparable.
type lazyName struct {
	get func() string
}

func lazy(name func() string) *lazyName {
	return &lazyName{get: sync.OnceValue(name)}
}
