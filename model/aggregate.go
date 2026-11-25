package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// An aggregateLoad is an aggregate of a relationship's rows to load into
// the field tagged for it, of the rows that query keeps when it isn't nil.
type aggregateLoad struct {
	relation, fn, column string
	query                constraint
}

// WithCount counts each model's related models, without loading them,
// into the field tagged model:"count" whose name is the relationship's
// followed by Count:
//
//	type Post struct {
//		// ...
//		Comments      []Comment `json:"comments,omitzero" model:"has_many"`
//		CommentsCount int       `json:"comments_count" model:"count"`
//	}
//
//	posts, err := model.Query[Post]().WithCount("comments").Get(ctx)
func (b *Builder[T]) WithCount(relations ...string) *Builder[T] {
	c := b
	for _, relation := range relations {
		c = c.withAggregate(relation, "count", "", nil)
	}

	return c
}

// WithCountQuery counts each model's related models that query's
// conditions match, such as each post's approved comments.
func (b *Builder[T]) WithCountQuery[R any](relation string, query func(*Builder[R]) *Builder[R]) *Builder[T] {
	b.schema.aggregated(relation, "count", "")
	checkRelated[R](b.schema, relation, "WithCountQuery")

	return b.withAggregate(relation, "count", "", constrain(query))
}

// WithSum adds up the related models' column for each model, without
// loading them, into the field tagged model:"sum=relation.column":
//
//	type User struct {
//		// ...
//		Posts      []Post `json:"posts,omitzero" model:"has_many"`
//		PostsVotes int64  `json:"posts_votes" model:"sum=posts.votes"`
//	}
//
//	users, err := model.Query[User]().WithSum("posts", "votes").Get(ctx)
//
// A model without related models sums to 0.
func (b *Builder[T]) WithSum(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "sum", column, nil)
}

// WithAvg averages the related models' column for each model into the
// field tagged model:"avg=relation.column", a float or a pointer to one,
// which stays nil for a model without related models.
func (b *Builder[T]) WithAvg(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "avg", column, nil)
}

// WithMin reads the smallest value of the related models' column for each
// model into the field tagged model:"min=relation.column". Make the field
// a pointer when a model may have no related models, so it stays nil.
func (b *Builder[T]) WithMin(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "min", column, nil)
}

// WithMax reads the largest value of the related models' column for each
// model into the field tagged model:"max=relation.column", as WithMin
// does.
func (b *Builder[T]) WithMax(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "max", column, nil)
}

// WithExists sets the bool field tagged model:"exists=relation" of each
// model to whether it has any related models, without loading them.
func (b *Builder[T]) WithExists(relations ...string) *Builder[T] {
	c := b
	for _, relation := range relations {
		c = c.withAggregate(relation, "exists", "", nil)
	}

	return c
}

// LoadCount counts the related models of a model you already have into its
// count fields, as [Builder.WithCount] does in a query, such as a user from
// a route parameter:
//
//	user, err := model.Find[User](ctx, r.PathValue("user"))
//	// ...
//	err = model.LoadCount(ctx, &user, "posts")
//
// To count the related models of every model a query reads, use
// [Builder.WithCount] on the query instead.
func LoadCount[T any](ctx context.Context, m *T, relations ...string) error {
	return query[T]().WithCount(relations...).load(ctx, values(m))
}

// LoadExists sets a model's fields tagged model:"exists=relation", as
// [Builder.WithExists] does in a query.
func LoadExists[T any](ctx context.Context, m *T, relations ...string) error {
	return query[T]().WithExists(relations...).load(ctx, values(m))
}

// LoadSum adds up a model's related models' column into its field tagged
// model:"sum=relation.column", as [Builder.WithSum] does in a query:
//
//	err := model.LoadSum(ctx, &user, "posts", "votes")
func LoadSum[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithSum(relation, column).load(ctx, values(m))
}

// LoadAvg averages a model's related models' column into its field tagged
// model:"avg=relation.column", as [Builder.WithAvg] does in a query.
func LoadAvg[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithAvg(relation, column).load(ctx, values(m))
}

// LoadMin reads the smallest value of a model's related models' column into
// its field tagged model:"min=relation.column", as [Builder.WithMin] does
// in a query.
func LoadMin[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithMin(relation, column).load(ctx, values(m))
}

// LoadMax reads the largest value of a model's related models' column into
// its field tagged model:"max=relation.column", as [Builder.WithMax] does
// in a query.
func LoadMax[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithMax(relation, column).load(ctx, values(m))
}

// values returns m as the one model to load into.
func values[T any](m *T) []reflect.Value {
	return []reflect.Value{reflect.ValueOf(m).Elem()}
}

func (b *Builder[T]) withAggregate(relation, fn, column string, query constraint) *Builder[T] {
	r, _ := b.schema.aggregated(relation, fn, column)
	if column != "" {
		schemaFor(r.related).column(column)
	}

	return b.withLoading(loading{aggregates: []aggregateLoad{{relation, fn, column, query}}})
}

// aggregated returns the relationship called name, and its field tagged
// with the aggregate fn of column. It panics when it has no such field.
func (s *schema) aggregated(name, fn, column string) (*relation, aggregateField) {
	r := s.relation(name)
	if r.kind == morphTo {
		panic(fmt.Sprintf("model: %s's %s is a morph_to relationship, which refers to one model, so it has no %s: filter with Has instead", s.name, name, fn))
	}
	for _, a := range r.aggregates {
		if a.fn == fn && a.column == column {
			return r, a
		}
	}
	if fn == "count" {
		panic(fmt.Sprintf("model: %s's %s has no count field: add %sCount int `model:\"count\"`", s.name, name, r.fieldName))
	}
	tag := fn + "=" + name
	if column != "" {
		tag += "." + column
	}
	panic(fmt.Sprintf("model: %s has no field for the %s of its %s: add a field tagged model:%q", s.name, fn, name, tag))
}

// loadAggregate reads the aggregate of every model's related rows in one
// query, and sets each model's field for it. A model without related rows
// counts 0, and holds the zero value of another aggregate's field.
func (s *schema) loadAggregate(ctx context.Context, models []reflect.Value, a aggregateLoad) error {
	r, f := s.aggregated(a.relation, a.fn, a.column)
	related := schemaFor(r.related)
	k := r.keys(s, related)
	local := s.keyField(k.local, r)
	fieldType := models[0].FieldByIndex(f.index).Type()
	valueType := fieldType
	if valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
	}
	counts := a.fn == "count" || a.fn == "exists"
	scanType := valueType
	if counts {
		scanType = reflect.TypeFor[int64]()
	}

	values := map[string]reflect.Value{}
	if keys := keysOf(models, local); len(keys) > 0 {
		expr := "count(*)"
		if !counts {
			expr = a.fn + "(" + db.From(ctx).Dialect().Quote(related.column(a.column)) + ")"
		}
		rows := reflect.New(reflect.SliceOf(reflect.StructOf([]reflect.StructField{
			{Name: "LaravelParent", Type: reflect.TypeFor[any](), Tag: `db:"laravel_parent"`},
			{Name: "LaravelValue", Type: reflect.PointerTo(scanType), Tag: `db:"laravel_value"`},
		}))).Elem()
		q := r.rows(s, related, keys).WhereIn(k.remote, keys)
		if a.query != nil {
			q, _ = a.query(q)
		}
		q = q.Select(k.remote + " as laravel_parent").
			SelectRaw(expr + " as laravel_value").
			GroupBy(k.remote)
		if err := q.Get(ctx, rows.Addr().Interface()); err != nil {
			return err
		}
		for i := range rows.Len() {
			row := rows.Index(i)
			if value := row.Field(1); !value.IsNil() {
				values[keyString(row.Field(0).Interface())] = value.Elem()
			}
		}
	}

	for _, m := range models {
		target := m.FieldByIndex(f.index)
		target.SetZero()
		var value reflect.Value
		key, hasKey := keyValue(local.Value(m))
		ok := false
		if hasKey {
			value, ok = values[keyString(key)]
		}
		switch {
		case a.fn == "count" && ok:
			value = value.Convert(valueType)
		case a.fn == "count":
			value, ok = reflect.Zero(valueType), true
		case a.fn == "exists" && hasKey:
			value, ok = reflect.ValueOf(ok && value.Int() > 0).Convert(valueType), true
		}
		switch {
		case !ok:
		case target.Kind() == reflect.Pointer:
			target.Set(reflect.New(fieldType.Elem()))
			target.Elem().Set(value)
		default:
			target.Set(value)
		}
	}

	return nil
}
