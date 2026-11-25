package model

import (
	"context"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"strings"

	"go.laravel.com/db"
)

// A Builder is a query whose rows are models of type T. It has the clauses
// of a [db.Query], and like one, each method returns a new builder, so a
// builder can be kept and run more than once.
//
// The columns a clause names are checked against T's fields, and a column T
// doesn't have panics with the columns it does have. After a join, name the
// other table's columns with the table, as in users.name: a column without
// one is T's.
//
// A model query reads every column of T's table. To read some columns, as
// a subquery does, use [Builder.Select]. To group rows, start a query with
// [db.Table] instead.
//
// The query runs on the connection of the ctx that runs it, as db.From
// finds it, so it joins the transaction that ctx is in.
type Builder[T any] struct {
	schema *schema
	// conn is the connection from On, or nil for the connection of the
	// ctx that runs the query.
	conn    *db.DB
	query   *db.Query
	loading loading
	// unioned reports whether the query has a union, whose order names the
	// columns without the table.
	unioned bool
}

// Query starts a query on T's table:
//
//	posts, err := model.Query[Post]().Where("votes", ">", 100).Get(ctx)
func Query[T any]() *Builder[T] {
	b := query[T]()
	if b.schema.join != nil {
		panic(fmt.Sprintf("model: %s holds a %s with its join row, so it's read through the relationship that joins them, with model.Related[%[1]s] or With", reflect.TypeFor[T](), b.schema.name))
	}

	return b
}

// query starts a query on T's table, which may be an element type's.
func query[T any]() *Builder[T] {
	s := schemaOf[T]()

	return &Builder[T]{schema: s, query: db.Table(s.table).Select(s.table + ".*")}
}

// On returns a copy of the builder that runs on conn, and loads
// relationships from it, rather than from the connection of the ctx that
// runs it, for code that holds a *db.DB, such as one from db.Open.
func (b *Builder[T]) On(conn *db.DB) *Builder[T] {
	c := *b
	c.conn = conn

	return &c
}

// context returns the context the builder's queries run with: ctx, on the
// connection from On when it has one.
func (b *Builder[T]) context(ctx context.Context) context.Context {
	if b.conn == nil {
		return ctx
	}

	return b.conn.Context(ctx)
}

func (b *Builder[T]) with(q *db.Query) *Builder[T] {
	c := *b
	c.query = q

	return &c
}

// Where adds a condition, such as Where("votes", ">", 100), as
// [db.Query.Where] does. A field tagged db:",embed" compares every column
// it spans, so Where("total", "=", price) matches both total_amount and
// total_currency.
func (b *Builder[T]) Where(column, operator string, value any) *Builder[T] {
	if e, ok := b.schema.embedded(column); ok {
		return b.with(b.query.WhereGroup(e.equals(b.schema, operator, value)))
	}

	return b.with(b.query.Where(b.schema.column(column), operator, value))
}

// OrWhere adds a condition joined to the ones before it with or.
func (b *Builder[T]) OrWhere(column, operator string, value any) *Builder[T] {
	if e, ok := b.schema.embedded(column); ok {
		return b.with(b.query.OrWhereGroup(e.equals(b.schema, operator, value)))
	}

	return b.with(b.query.OrWhere(b.schema.column(column), operator, value))
}

// WhereGroup adds conditions in parentheses, joined to the ones before with
// and.
func (b *Builder[T]) WhereGroup(group func(*Builder[T]) *Builder[T]) *Builder[T] {
	return b.with(b.query.WhereGroup(b.inner(group)))
}

// OrWhereGroup adds conditions in parentheses, joined to the ones before
// with or.
func (b *Builder[T]) OrWhereGroup(group func(*Builder[T]) *Builder[T]) *Builder[T] {
	return b.with(b.query.OrWhereGroup(b.inner(group)))
}

func (b *Builder[T]) inner(group func(*Builder[T]) *Builder[T]) func(*db.Query) *db.Query {
	return func(q *db.Query) *db.Query {
		return group(b.with(q)).query
	}
}

// WhereIn adds a condition that the column's value is in values, a slice
// or a subquery. An empty slice matches no models.
func (b *Builder[T]) WhereIn(column string, values any) *Builder[T] {
	return b.with(b.query.WhereIn(b.schema.column(column), values))
}

// WhereNotIn adds a condition that the column's value isn't in values.
func (b *Builder[T]) WhereNotIn(column string, values any) *Builder[T] {
	return b.with(b.query.WhereNotIn(b.schema.column(column), values))
}

// WhereNull adds a condition that the column is null.
func (b *Builder[T]) WhereNull(column string) *Builder[T] {
	return b.with(b.query.WhereNull(b.schema.column(column)))
}

// WhereNotNull adds a condition that the column isn't null.
func (b *Builder[T]) WhereNotNull(column string) *Builder[T] {
	return b.with(b.query.WhereNotNull(b.schema.column(column)))
}

// WhereBetween adds a condition that the column is from low to high,
// inclusive.
func (b *Builder[T]) WhereBetween(column string, low, high any) *Builder[T] {
	return b.with(b.query.WhereBetween(b.schema.column(column), low, high))
}

// WhereColumn compares two columns, such as WhereColumn("updated_at", ">",
// "created_at").
func (b *Builder[T]) WhereColumn(first, operator, second string) *Builder[T] {
	return b.with(b.query.WhereColumn(b.schema.column(first), operator, b.schema.column(second)))
}

// WhereDate adds a condition on the date part of a date and time column,
// such as WhereDate("created_at", "=", "2026-10-31"), as
// [db.Query.WhereDate] does.
func (b *Builder[T]) WhereDate(column, operator string, value any) *Builder[T] {
	return b.with(b.query.WhereDate(b.schema.column(column), operator, value))
}

// WhereTime adds a condition on the time of day of a date and time column,
// such as WhereTime("created_at", ">=", "17:00:00").
func (b *Builder[T]) WhereTime(column, operator string, value any) *Builder[T] {
	return b.with(b.query.WhereTime(b.schema.column(column), operator, value))
}

// WhereYear adds a condition on the year of a date column.
func (b *Builder[T]) WhereYear(column, operator string, year int) *Builder[T] {
	return b.with(b.query.WhereYear(b.schema.column(column), operator, year))
}

// WhereMonth adds a condition on the month of a date column, from 1 for
// January to 12.
func (b *Builder[T]) WhereMonth(column, operator string, month int) *Builder[T] {
	return b.with(b.query.WhereMonth(b.schema.column(column), operator, month))
}

// WhereDay adds a condition on the day of the month of a date column.
func (b *Builder[T]) WhereDay(column, operator string, day int) *Builder[T] {
	return b.with(b.query.WhereDay(b.schema.column(column), operator, day))
}

// WhereJSONContains adds a condition that the JSON document in column, or
// at its path, contains value, as [db.Query.WhereJSONContains] does:
//
//	model.Query[User]().WhereJSONContains("options->languages", "en")
func (b *Builder[T]) WhereJSONContains(column string, value any) *Builder[T] {
	return b.with(b.query.WhereJSONContains(b.schema.column(column), value))
}

// WhereJSONDoesntContain adds a condition that the JSON document in column,
// or at its path, doesn't contain value.
func (b *Builder[T]) WhereJSONDoesntContain(column string, value any) *Builder[T] {
	return b.with(b.query.WhereJSONDoesntContain(b.schema.column(column), value))
}

// WhereJSONLength adds a condition on the length of the JSON array in
// column, or at its path, such as WhereJSONLength("options->languages", ">",
// 1).
func (b *Builder[T]) WhereJSONLength(column, operator string, length int) *Builder[T] {
	return b.with(b.query.WhereJSONLength(b.schema.column(column), operator, length))
}

// WhereFullText adds a condition that the search's columns match its terms,
// as [db.Query.WhereFullText] does.
func (b *Builder[T]) WhereFullText(search db.FullText) *Builder[T] {
	return b.with(b.query.WhereFullText(b.schema.search(search)))
}

// OrderByRelevance sorts the models by how well they match the search,
// best first.
func (b *Builder[T]) OrderByRelevance(search db.FullText) *Builder[T] {
	return b.with(b.query.OrderByRelevance(b.schema.search(search)))
}

// search checks the columns of a full-text search and qualifies them with
// the table.
func (s *schema) search(search db.FullText) db.FullText {
	columns := make([]string, len(search.Columns))
	for i, column := range search.Columns {
		columns[i] = s.column(column)
	}
	search.Columns = columns

	return search
}

// WhereVectorSimilarTo keeps the models whose vector column has a cosine
// similarity of at least minSimilarity to the embedding, most similar
// first, as [db.Query.WhereVectorSimilarTo] does.
func (b *Builder[T]) WhereVectorSimilarTo(column string, embedding db.Vector, minSimilarity float64) *Builder[T] {
	return b.with(b.query.WhereVectorSimilarTo(b.schema.column(column), embedding, minSimilarity))
}

// OrderByVectorDistance sorts the models by the cosine distance between
// their vector column and the embedding, nearest first.
func (b *Builder[T]) OrderByVectorDistance(column string, embedding db.Vector) *Builder[T] {
	return b.with(b.query.OrderByVectorDistance(b.schema.column(column), embedding))
}

// WhereRaw adds a raw condition, joined with and. Its columns aren't
// checked.
func (b *Builder[T]) WhereRaw(sql string, args ...any) *Builder[T] {
	return b.with(b.query.WhereRaw(sql, args...))
}

// OrWhereRaw adds a raw condition, joined with or.
func (b *Builder[T]) OrWhereRaw(sql string, args ...any) *Builder[T] {
	return b.with(b.query.OrWhereRaw(sql, args...))
}

// Join adds an inner join, such as Join("users", "users.id", "=",
// "user_id"), to filter the models by another table's rows.
func (b *Builder[T]) Join(table, first, operator, second string) *Builder[T] {
	return b.with(b.query.Join(table, b.schema.column(first), operator, b.schema.column(second)))
}

// LeftJoin adds a left join.
func (b *Builder[T]) LeftJoin(table, first, operator, second string) *Builder[T] {
	return b.with(b.query.LeftJoin(table, b.schema.column(first), operator, b.schema.column(second)))
}

// Distinct reads each model once, for a query whose joins match a model
// more than once.
func (b *Builder[T]) Distinct() *Builder[T] {
	return b.with(b.query.Distinct())
}

// GroupBy groups the rows by the columns, for a HavingRaw condition on
// each model's joined rows:
//
//	model.Query[Post]().
//		Join("comments", "comments.post_id", "=", "id").
//		GroupBy("id").
//		HavingRaw("count(*) > ?", 10)
func (b *Builder[T]) GroupBy(columns ...string) *Builder[T] {
	checked := make([]string, len(columns))
	for i, column := range columns {
		checked[i] = b.schema.column(column)
	}

	return b.with(b.query.GroupBy(checked...))
}

// HavingRaw adds a raw condition on the groups. Its columns aren't
// checked.
func (b *Builder[T]) HavingRaw(sql string, args ...any) *Builder[T] {
	return b.with(b.query.HavingRaw(sql, args...))
}

// Union adds the models of another query that this one doesn't already
// have, as [db.Query.Union] does. The query's order, limit, and offset
// apply to all the models, so add the order after Union:
//
//	model.Query[Post]().Where("votes", ">", 100).Union(model.Query[Post]().Where("featured", "=", true)).Latest("id")
//
// A union compares whole rows, which PostgreSQL can't do for json columns,
// so give such a model jsonb columns.
func (b *Builder[T]) Union(other *Builder[T]) *Builder[T] {
	c := b.with(b.query.Union(other.query))
	c.unioned = true

	return c
}

// UnionAll adds the models of another query, keeping the ones both have.
func (b *Builder[T]) UnionAll(other *Builder[T]) *Builder[T] {
	c := b.with(b.query.UnionAll(other.query))
	c.unioned = true

	return c
}

// OrderBy sorts the models by the column, smallest first. Each later
// OrderBy sorts the models the earlier ones leave tied.
func (b *Builder[T]) OrderBy(column string) *Builder[T] {
	return b.with(b.query.OrderBy(b.orderColumn(column)))
}

// OrderByDesc sorts the models by the column, largest first.
func (b *Builder[T]) OrderByDesc(column string) *Builder[T] {
	return b.with(b.query.OrderByDesc(b.orderColumn(column)))
}

// OrderBySub sorts the models by a subquery's value, which reads one
// column of one row, smallest first, such as each user's most recent
// login:
//
//	lastLogin := db.Table("logins").SelectRaw("max(created_at)").WhereColumn("logins.user_id", "=", "users.id")
//	users, err := model.Query[User]().OrderBySub(lastLogin).Get(ctx)
func (b *Builder[T]) OrderBySub(sub *db.Query) *Builder[T] {
	return b.with(b.query.OrderBySub(sub))
}

// OrderBySubDesc sorts the models by a subquery's value, largest first.
func (b *Builder[T]) OrderBySubDesc(sub *db.Query) *Builder[T] {
	return b.with(b.query.OrderBySubDesc(sub))
}

// orderColumn checks a column an order names, and qualifies it with the
// table unless the query has a union, whose order applies to the rows of
// every query in it.
func (b *Builder[T]) orderColumn(column string) string {
	qualified := b.schema.column(column)
	if !b.unioned {
		return qualified
	}

	return strings.TrimPrefix(qualified, b.schema.table+".")
}

// OrderByRaw sorts the models by raw SQL.
func (b *Builder[T]) OrderByRaw(sql string, args ...any) *Builder[T] {
	return b.with(b.query.OrderByRaw(sql, args...))
}

// Latest sorts the models by the column, newest first.
func (b *Builder[T]) Latest(column string) *Builder[T] {
	return b.OrderByDesc(column)
}

// Oldest sorts the models by the column, oldest first.
func (b *Builder[T]) Oldest(column string) *Builder[T] {
	return b.OrderBy(column)
}

// Limit reads at most n models.
func (b *Builder[T]) Limit(n int) *Builder[T] {
	return b.with(b.query.Limit(n))
}

// Offset skips the first n models.
func (b *Builder[T]) Offset(n int) *Builder[T] {
	return b.with(b.query.Offset(n))
}

// LimitPer applies Limit and Offset to each group of models with the same
// value in column, as [db.Query.LimitPer] does, so this reads each user's
// three newest posts:
//
//	model.Query[Post]().WhereIn("user_id", ids).Latest("id").Limit(3).LimitPer("user_id")
func (b *Builder[T]) LimitPer(column string) *Builder[T] {
	return b.with(b.query.LimitPer(b.schema.column(column)))
}

// LockForUpdate locks the rows it reads until the transaction ends, as
// [db.Query.LockForUpdate] does.
func (b *Builder[T]) LockForUpdate() *Builder[T] {
	return b.with(b.query.LockForUpdate())
}

// SharedLock stops other transactions from changing the rows it reads
// until the transaction ends.
func (b *Builder[T]) SharedLock() *Builder[T] {
	return b.with(b.query.SharedLock())
}

// SkipLocked leaves out the rows that another transaction has locked, as
// [db.Query.SkipLocked] does, so several workers can each claim a
// different model.
func (b *Builder[T]) SkipLocked() *Builder[T] {
	return b.with(b.query.SkipLocked())
}

// NoWait fails the query at once when another transaction has locked a row
// it reads, as [db.Query.NoWait] does.
func (b *Builder[T]) NoWait() *Builder[T] {
	return b.with(b.query.NoWait())
}

// When applies fn when condition is true, for a clause that depends on
// input.
func (b *Builder[T]) When(condition bool, fn func(*Builder[T]) *Builder[T]) *Builder[T] {
	if !condition {
		return b
	}

	return fn(b)
}

// Scope applies a function that adds clauses, such as one that keeps the
// popular posts:
//
//	func Popular(q *model.Builder[Post]) *model.Builder[Post] {
//		return q.Where("votes", ">", 100).WhereNotNull("published_at")
//	}
//
//	posts, err := model.Query[Post]().Scope(Popular).Get(ctx)
//
// The conditions the scope adds are in parentheses, so an OrWhere among
// them can't match models that the conditions around them leave out.
func (b *Builder[T]) Scope(scope func(*Builder[T]) *Builder[T]) *Builder[T] {
	var scoped *Builder[T]
	q := b.query.Scoped(func(q *db.Query) *db.Query {
		scoped = scope(b.with(q))
		return scoped.query
	})

	return scoped.with(q)
}

// Select returns the query of the matching models' columns, which reads
// the columns rather than the models, for a [db.Query] or another model
// query to use as a subquery:
//
//	banned := model.Query[User]().Where("banned", "=", true).Select("id")
//	posts, err := model.Query[Post]().WhereIn("user_id", banned).Get(ctx)
//
// The columns are checked against T's fields, as a clause's are.
func (b *Builder[T]) Select(columns ...string) *db.Query {
	qualified := make([]string, len(columns))
	for i, column := range columns {
		qualified[i] = b.schema.column(column)
	}
	if !b.unioned {
		return b.query.Reselect(qualified...)
	}

	// Each query of a union reads every column, so the columns come from
	// the union's rows, which name them without the table.
	for i, column := range qualified {
		qualified[i] = strings.TrimPrefix(column, b.schema.table+".")
	}

	return db.TableSub(b.query, "laravel_union").Select(qualified...)
}

// ToSQL returns the select statement the query runs with ctx, and its
// values.
func (b *Builder[T]) ToSQL(ctx context.Context) (string, []any, error) {
	return b.query.ToSQL(b.context(ctx))
}

// Get returns every matching model, with the relationships that With
// loads. No match is an empty slice, which encodes to JSON as [].
func (b *Builder[T]) Get(ctx context.Context) ([]T, error) {
	ctx = b.context(ctx)
	models, err := b.get(ctx, b.query)
	if err != nil {
		return models, err
	}

	return models, b.loadAll(ctx, models)
}

// get reads q's rows as models, without loading relationships. The rows of
// an element type scan with their join rows.
func (b *Builder[T]) get(ctx context.Context, q *db.Query) ([]T, error) {
	models := []T{}
	if b.schema.join == nil {
		return models, q.Get(ctx, &models)
	}

	rows := reflect.New(reflect.SliceOf(b.schema.rowType(reflect.TypeFor[T]()))).Elem()
	if err := q.Get(ctx, rows.Addr().Interface()); err != nil {
		return models, err
	}
	for i := range rows.Len() {
		models = append(models, b.schema.fromRow(rows.Index(i)).Interface().(T))
	}

	return models, nil
}

// First returns the first matching model. No match is a [*db.NotFoundError],
// which responds with a 404.
func (b *Builder[T]) First(ctx context.Context) (T, error) {
	return b.one(ctx, 1)
}

// Find returns the model whose ID is key. A string key is parsed to the ID
// field's type, so a route parameter works as it is, and one that doesn't
// parse, such as hello for an int64 ID, finds nothing. A key of another
// type, such as an int64 you already have, is used as it is.
func (b *Builder[T]) Find(ctx context.Context, key any) (T, error) {
	id := key
	if text, ok := key.(string); ok {
		parsed, ok := b.schema.parseKey(text)
		if !ok {
			var zero T
			return zero, &db.NotFoundError{Table: b.schema.table}
		}
		id = parsed
	}

	return b.Where(b.schema.key.Column, "=", id).First(ctx)
}

// Sole returns the only matching model. No match is a [*db.NotFoundError],
// and more than one is a [*db.MultipleRowsError].
func (b *Builder[T]) Sole(ctx context.Context) (T, error) {
	return b.one(ctx, 2)
}

// one reads up to limit models, and returns the one that matched, with its
// relationships loaded. No match is a [*db.NotFoundError], and more than
// one is a [*db.MultipleRowsError].
func (b *Builder[T]) one(ctx context.Context, limit int) (T, error) {
	ctx = b.context(ctx)
	var m T
	models, err := b.get(ctx, b.query.Limit(limit))
	switch {
	case err != nil:
		return m, err
	case len(models) == 0:
		return m, &db.NotFoundError{Table: b.schema.table}
	case len(models) > 1:
		return m, &db.MultipleRowsError{Table: b.schema.table}
	}
	m = models[0]

	return m, b.load(ctx, []reflect.Value{reflect.ValueOf(&m).Elem()})
}

// Count returns how many models match.
func (b *Builder[T]) Count(ctx context.Context) (int, error) {
	return b.query.Count(b.context(ctx))
}

// Exists reports whether any model matches.
func (b *Builder[T]) Exists(ctx context.Context) (bool, error) {
	return b.query.Exists(b.context(ctx))
}

// CountDistinct returns how many different values the column holds in the
// matching models, leaving out null.
func (b *Builder[T]) CountDistinct(ctx context.Context, column string) (int, error) {
	return b.query.CountDistinct(b.context(ctx), b.schema.column(column))
}

// Sum returns the sum of the column over the matching models, as V, which
// is 0 when none match:
//
//	votes, err := model.Query[Post]().Where("user_id", "=", user.ID).Sum[int64](ctx, "votes")
func (b *Builder[T]) Sum[V any](ctx context.Context, column string) (V, error) {
	return b.query.Sum[V](b.context(ctx), b.schema.column(column))
}

// Avg returns the average of the column over the matching models, as V.
// When no model may match, which averages to null, V is a pointer, such as
// *float64, which is then nil.
func (b *Builder[T]) Avg[V any](ctx context.Context, column string) (V, error) {
	return b.query.Avg[V](b.context(ctx), b.schema.column(column))
}

// Min returns the column's smallest value in the matching models, as V.
// When no model may match, V is a pointer, which is then nil.
func (b *Builder[T]) Min[V any](ctx context.Context, column string) (V, error) {
	return b.query.Min[V](b.context(ctx), b.schema.column(column))
}

// Max returns the column's largest value in the matching models, as V.
// When no model may match, V is a pointer, which is then nil.
func (b *Builder[T]) Max[V any](ctx context.Context, column string) (V, error) {
	return b.query.Max[V](b.context(ctx), b.schema.column(column))
}

// Value returns one column of the first matching model, as V, without
// reading the model. No match is a [*db.NotFoundError]:
//
//	title, err := model.Query[Post]().Latest("votes").Value[string](ctx, "title")
func (b *Builder[T]) Value[V any](ctx context.Context, column string) (V, error) {
	return b.query.Value[V](b.context(ctx), b.schema.column(column))
}

// Pluck returns one column of every matching model, as V:
//
//	titles, err := model.Query[Post]().OrderBy("title").Pluck[string](ctx, "title")
func (b *Builder[T]) Pluck[V any](ctx context.Context, column string) ([]V, error) {
	return b.query.Pluck[V](b.context(ctx), b.schema.column(column))
}

// Chunk reads the matching models in pages of size, in the query's order,
// and loads the relationships that With names into each page. Each page
// skips the models of the pages before it, so a loop that changes or
// deletes the models it reads, or their order, may skip some: use
// ChunkByID for those. The models the order leaves tied are ordered by ID,
// so each page reads the same models every time.
func (b *Builder[T]) Chunk(ctx context.Context, size int) iter.Seq2[[]T, error] {
	ctx = b.context(ctx)
	ordered := b.OrderBy(b.schema.key.Column)
	return func(yield func([]T, error) bool) {
		for page := 0; ; page++ {
			models, err := ordered.get(ctx, ordered.query.Offset(page*size).Limit(size))
			if err == nil && len(models) == 0 {
				return
			}
			if err == nil {
				err = ordered.loadAll(ctx, models)
			}
			if !yield(models, err) || err != nil || len(models) < size {
				return
			}
		}
	}
}

// ChunkByID reads the matching models in pages of size, ordered by ID, as
// [db.Query.ChunkByID] does, so the loop may change or delete them.
// Each page loads the relationships that With names.
func (b *Builder[T]) ChunkByID(ctx context.Context, size int) iter.Seq2[[]T, error] {
	ctx = b.context(ctx)

	return b.loaded(ctx, b.query.ChunkByIDFunc(ctx, size, b.schema.key.Column, b.get))
}

// LazyByID reads the models a page at a time, as ChunkByID does, and
// yields them one at a time.
func (b *Builder[T]) LazyByID(ctx context.Context, size int) iter.Seq2[T, error] {
	return oneByOne(b.ChunkByID(ctx, size))
}

// loaded yields each page of pages with the relationships that With names
// loaded into it.
func (b *Builder[T]) loaded(ctx context.Context, pages iter.Seq2[[]T, error]) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		for models, err := range pages {
			if err == nil {
				err = b.loadAll(ctx, models)
			}
			if !yield(models, err) || err != nil {
				return
			}
		}
	}
}

// oneByOne yields the models of each page of pages, one at a time.
func oneByOne[T any](pages iter.Seq2[[]T, error]) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for models, err := range pages {
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, m := range models {
				if !yield(m, nil) {
					return
				}
			}
		}
	}
}

// Update sets the columns of every matching row, without reading them as
// models, and returns how many rows it changed. It sets updated_at too,
// when T has an UpdatedAt field and values doesn't.
func (b *Builder[T]) Update(ctx context.Context, values db.Values) (int64, error) {
	values, err := b.schema.encrypting(b.schema.touched(ctx, values))
	if err != nil {
		return 0, err
	}

	return b.query.Update(b.context(ctx), values)
}

// Increment adds by to the column of every matching row, in the database,
// without reading them as models, and returns how many rows it changed:
//
//	model.Query[Post]().Where("user_id", "=", user.ID).Increment(ctx, "votes", 1)
//
// It sets updated_at too, as Update does.
func (b *Builder[T]) Increment(ctx context.Context, column string, by int64) (int64, error) {
	return b.Update(ctx, db.Values{column: adding(b.context(ctx), column, by)})
}

// Decrement subtracts by from the column of every matching row, as
// Increment adds to it.
func (b *Builder[T]) Decrement(ctx context.Context, column string, by int64) (int64, error) {
	return b.Update(ctx, db.Values{column: adding(b.context(ctx), column, -by)})
}

// Delete deletes every matching row, without reading them as models, and
// returns how many it deleted.
func (b *Builder[T]) Delete(ctx context.Context) (int64, error) {
	return b.query.Delete(b.context(ctx))
}

// touched checks the columns of values and returns them with updated_at
// set, when the model has it and values doesn't. An embedded value sets
// the columns it spans.
func (s *schema) touched(ctx context.Context, values db.Values) db.Values {
	values = s.expand(values)
	for column := range values {
		s.field(jsonColumn(column))
	}
	if s.updatedAt == nil {
		return values
	}
	if _, ok := values[s.updatedAt.Column]; ok {
		return values
	}

	touched := maps.Clone(values)
	if touched == nil {
		touched = db.Values{}
	}
	touched[s.updatedAt.Column] = stampTime(ctx)

	return touched
}
