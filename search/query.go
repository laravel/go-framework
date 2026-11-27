package search

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/internal/searchengine"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
)

// Builder builds a search of models of type T. Like model.Builder, every
// method returns a new Builder without changing the receiver. Start one with
// [Query].
//
// Filters and orders name a column of T. A search may filter by the model's
// key and by fields tagged search:"filter", and sort by the key and by fields
// tagged search:"sort". A filter or an order on another column makes the
// terminal return an error that names the tag to add, so a search that works
// on the database engine works on the engines that keep an index. Matches
// that tie on every order are sorted by key, newest first.
type Builder[T any] struct {
	terms   string
	filters []searchengine.Filter
	orders  []searchengine.Order
	limit   int
	with    []string
}

// Query starts a search of T's models for terms, which [Builder.Get],
// [Builder.Paginate], and the other terminals run:
//
//	posts, err := search.Query[models.Post](r.Query("q")).WhereEq("published", true).Paginate(r, r.Page(15))
//
// A search needs terms: when terms is empty or blank, the terminals return
// an error that matches [ErrEmptyQuery] with [errors.Is]. List the models
// with model.Query when the search box is empty. The terms match as typed,
// so the % and _ in snake_case or 100% don't match other characters.
func Query[T any](terms string) *Builder[T] {
	return &Builder[T]{terms: terms}
}

func (b *Builder[T]) where(column string, op searchengine.Op, value any) *Builder[T] {
	c := *b
	c.filters = append(slices.Clip(b.filters), searchengine.Filter{Column: column, Op: op, Value: value})

	return &c
}

// WhereEq keeps the models whose column equals value.
func (b *Builder[T]) WhereEq(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Eq, value)
}

// WhereNe keeps the models whose column doesn't equal value.
func (b *Builder[T]) WhereNe(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Ne, value)
}

// WhereLt keeps the models whose column is less than value.
func (b *Builder[T]) WhereLt(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Lt, value)
}

// WhereLe keeps the models whose column is at most value.
func (b *Builder[T]) WhereLe(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Le, value)
}

// WhereGt keeps the models whose column is greater than value.
func (b *Builder[T]) WhereGt(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Gt, value)
}

// WhereGe keeps the models whose column is at least value.
func (b *Builder[T]) WhereGe(column string, value any) *Builder[T] {
	return b.where(column, searchengine.Ge, value)
}

// WhereIn keeps the models whose column equals one of values, a slice.
func (b *Builder[T]) WhereIn(column string, values any) *Builder[T] {
	return b.where(column, searchengine.In, values)
}

// WhereNotIn keeps the models whose column equals none of values, a slice.
func (b *Builder[T]) WhereNotIn(column string, values any) *Builder[T] {
	return b.where(column, searchengine.NotIn, values)
}

func (b *Builder[T]) order(column string, desc bool) *Builder[T] {
	c := *b
	c.orders = append(slices.Clip(b.orders), searchengine.Order{Column: column, Desc: desc})

	return &c
}

// OrderBy sorts the models by column in ascending order, in place of
// relevance. Later orders break ties in earlier ones.
func (b *Builder[T]) OrderBy(column string) *Builder[T] {
	return b.order(column, false)
}

// OrderByDesc sorts the models by column in descending order.
func (b *Builder[T]) OrderByDesc(column string) *Builder[T] {
	return b.order(column, true)
}

// Latest sorts the models by column in descending order, newest first.
func (b *Builder[T]) Latest(column string) *Builder[T] {
	return b.order(column, true)
}

// Oldest sorts the models by column in ascending order, oldest first.
func (b *Builder[T]) Oldest(column string) *Builder[T] {
	return b.order(column, false)
}

// Limit keeps at most n models in [Builder.Get] and [Builder.Keys]. The
// paginators read one page instead.
func (b *Builder[T]) Limit(n int) *Builder[T] {
	c := *b
	c.limit = n

	return &c
}

// With eager-loads relationships of the models a search returns, as
// model.Builder.With does, such as With("user", "comments.user").
func (b *Builder[T]) With(relations ...string) *Builder[T] {
	c := *b
	c.with = append(slices.Clip(b.with), relations...)

	return &c
}

// Get runs the search and returns the matching models, best match first, or
// in the order of [Builder.OrderBy]. When nothing matches, it returns an
// empty non-nil slice.
func (b *Builder[T]) Get(ctx context.Context) ([]T, error) {
	s, ix, err := b.prepare(ctx)
	if err != nil {
		return []T{}, err
	}
	if s.engine() == nil {
		return b.database(ctx, ix).When(b.limit > 0, limited[T](b.limit)).Get(ctx)
	}
	models, _, err := b.hits(ctx, s, ix, 0, b.limit)

	return models, err
}

// First runs the search and returns the best match. When nothing matches,
// it returns a [*db.NotFoundError], which maps to HTTP 404.
func (b *Builder[T]) First(ctx context.Context) (T, error) {
	models, err := b.Limit(1).Get(ctx)
	if err != nil || len(models) == 0 {
		var zero T
		if err == nil {
			err = &db.NotFoundError{Table: tableOf(reflect.TypeFor[T]())}
		}
		return zero, err
	}

	return models[0], nil
}

// Keys runs the search and returns the keys of the matching models, without
// loading the models.
func (b *Builder[T]) Keys(ctx context.Context) ([]any, error) {
	s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if s.engine() != nil {
		hits, err := s.engine().Search(ctx, &ix.Index, b.search(0, b.limit))
		return hits.Keys, err
	}

	keys := reflect.New(reflect.SliceOf(ix.Key.Type))
	if err := b.database(ctx, ix).When(b.limit > 0, limited[T](b.limit)).Select(ix.Key.Column).GetInto(ctx, keys.Interface()); err != nil {
		return nil, err
	}
	all := make([]any, keys.Elem().Len())
	for i := range all {
		all[i] = keys.Elem().Index(i).Interface()
	}

	return all, nil
}

// Paginate runs the search and returns one page of the matching models
// with the number that match in all. The page links keep the request's
// query string, so the next page searches for the same terms:
//
//	posts, err := search.Query[models.Post](r.Query("q")).Paginate(r, r.Page(15))
func (b *Builder[T]) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if s.engine() == nil {
		paginator, err := b.database(ctx, ix).Paginate(ctx, page)
		if err != nil {
			return nil, err
		}
		return paginator.WithQueryString(), nil
	}
	models, total, err := b.hits(ctx, s, ix, page.Offset(), max(page.Size, 1))
	if err != nil {
		return nil, err
	}

	return pagination.New(models, total, page).WithQueryString(), nil
}

// SimplePaginate runs the search and returns one page of the matching
// models, reading one more model instead of counting them to tell whether
// another page follows. The page links keep the request's query string.
func (b *Builder[T]) SimplePaginate(ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if s.engine() == nil {
		paginator, err := b.database(ctx, ix).SimplePaginate(ctx, page)
		if err != nil {
			return nil, err
		}
		return paginator.WithQueryString(), nil
	}
	models, _, err := b.hits(ctx, s, ix, page.Offset(), max(page.Size, 1)+1)
	if err != nil {
		return nil, err
	}

	return pagination.NewSimple(models, page).WithQueryString(), nil
}

// prepare returns the application's searcher and T's index, and checks the
// search's terms, filters, and orders.
func (b *Builder[T]) prepare(ctx context.Context) (*Searcher, *index, error) {
	s := from(ctx, "search.Query")
	ix, err := s.index(reflect.TypeFor[T]())
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(b.terms) == "" {
		return nil, nil, emptyQueryError{model: ix.Model}
	}

	var errs []error
	for _, f := range b.filters {
		errs = append(errs, ix.check(f.Column, "filter", func(f searchengine.Field) bool { return f.Filter }))
		if (f.Op == searchengine.In || f.Op == searchengine.NotIn) && !isList(f.Value) {
			errs = append(errs, fmt.Errorf("search: WhereIn and WhereNotIn take a slice of values for %s, but got a %T", f.Column, f.Value))
		}
	}
	for _, o := range b.orders {
		errs = append(errs, ix.check(o.Column, "sort", func(f searchengine.Field) bool { return f.Sort }))
	}

	return s, ix, errors.Join(errs...)
}

// limited returns a function that limits a model query to n models.
func limited[T any](n int) func(q *model.Builder[T]) *model.Builder[T] {
	return func(q *model.Builder[T]) *model.Builder[T] { return q.Limit(n) }
}

func isList(v any) bool {
	kind := reflect.ValueOf(v).Kind()
	return kind == reflect.Slice || kind == reflect.Array
}

// check returns an error unless a search may filter or sort on column, as
// option, the tag option that allows it, names the use, and has reports.
func (ix *index) check(column, option string, has func(searchengine.Field) bool) error {
	if column == ix.Key.Column {
		return nil
	}
	f, tagged := ix.Field(column)
	if tagged && has(f) {
		return nil
	}
	if sf, ok := ix.structField(column); ok {
		return fmt.Errorf("search: a search of `%s` can't %s on `%s`, which isn't tagged `search:%q`; add `%[2]s` to the search tag of `%[1]s`'s `%[5]s` field", ix.Model, option, column, option, sf.Name)
	}

	return fmt.Errorf("search: `%s` has no column `%s`", ix.Model, column)
}

// structField returns the struct field of the model's column.
func (ix *index) structField(column string) (reflect.StructField, bool) {
	for _, f := range db.Fields(ix.Model) {
		if f.Column == column {
			return ix.Model.FieldByIndex(f.Index), true
		}
	}

	return reflect.StructField{}, false
}

// database returns the database engine's search: a model query of the rows
// SearchIndexed keeps whose text fields match the terms, with the search's
// filters and orders, or relevance without any, and then the key, newest
// first.
func (b *Builder[T]) database(ctx context.Context, ix *index) *model.Builder[T] {
	q := model.Query[T]()
	if indexed, ok := any(new(T)).(interface {
		SearchIndexed(q *model.Builder[T]) *model.Builder[T]
	}); ok {
		q = q.Scope(indexed.SearchIndexed)
	}
	dialect := db.From(ctx).Dialect()
	q = q.WhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
		return matching(q, ix, b.terms, dialect)
	})

	for _, f := range b.filters {
		switch f.Op {
		case searchengine.In:
			q = q.WhereIn(f.Column, f.Value)
		case searchengine.NotIn:
			q = q.WhereNotIn(f.Column, f.Value)
		default:
			q = q.Where(f.Column, [...]string{"=", "!=", "<", "<=", ">", ">="}[f.Op], f.Value)
		}
	}

	if columns := ix.fullText(); len(b.orders) == 0 && len(columns) > 0 && dialect != db.SQLite {
		q = q.OrderByRelevance(db.FullText{Columns: columns, Terms: b.terms})
	}
	for _, o := range b.orders {
		if o.Desc {
			q = q.OrderByDesc(o.Column)
		} else {
			q = q.OrderBy(o.Column)
		}
	}
	// Matches that tie stay on the same page from one request to the next...
	q = q.OrderByDesc(ix.Key.Column)

	return q.With(b.with...)
}

// matching returns q with a condition for each text field, joined with OR:
// like '%terms%' for text, like 'terms%' for prefix, and a full-text search
// of the fulltext fields together, which SQLite matches with like instead.
// The terms' %, _, and \ match as typed. A text-tagged integer key matches
// terms that parse as the key exactly.
func matching[T any](q *model.Builder[T], ix *index, terms string, dialect db.Dialect) *model.Builder[T] {
	escaped := likeEscaper.Replace(terms)
	var fullText []string
	for _, f := range ix.Fields {
		switch {
		case f.Match == searchengine.NoMatch:
		case f.Column == ix.Key.Column && isInteger(ix.Key.Type):
			if key, err := strconv.ParseInt(terms, 10, 64); err == nil {
				q = q.OrWhere(f.Column, "=", key)
			}
		case f.Match == searchengine.FullText && dialect != db.SQLite:
			fullText = append(fullText, f.Column)
		case f.Match == searchengine.Prefix:
			q = q.OrWhereRaw(like(dialect, ix.Table+"."+f.Column), escaped+"%", likeEscape)
		default:
			q = q.OrWhereRaw(like(dialect, ix.Table+"."+f.Column), "%"+escaped+"%", likeEscape)
		}
	}
	if len(fullText) > 0 {
		q = q.OrWhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
			return q.WhereFullText(db.FullText{Columns: fullText, Terms: terms})
		})
	}

	return q
}

// likeEscape is the escape character of the like patterns that matching
// builds, on every database.
const likeEscape = `\`

// likeEscaper escapes the characters a like pattern gives a meaning to.
var likeEscaper = strings.NewReplacer(likeEscape, likeEscape+likeEscape, "%", likeEscape+"%", "_", likeEscape+"_")

// like returns a condition that column matches a pattern, ignoring case,
// with the pattern and the escape character as its arguments.
func like(dialect db.Dialect, column string) string {
	column = dialect.Quote(column)
	switch dialect {
	case db.Postgres:
		return column + " ilike ? escape ?"
	case db.MySQL, db.MariaDB:
		return "lower(" + column + ") like lower(?) escape ?"
	}

	return column + " like ? escape ?"
}

func isInteger(t reflect.Type) bool {
	switch underlying(t).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}

	return false
}

// fullText returns the columns of the fields tagged fulltext.
func (ix *index) fullText() []string {
	var columns []string
	for _, f := range ix.Fields {
		if f.Match == searchengine.FullText {
			columns = append(columns, f.Column)
		}
	}

	return columns
}

// search returns what the search asks an engine.
func (b *Builder[T]) search(offset, limit int) searchengine.Search {
	return searchengine.Search{Terms: b.terms, Filters: b.filters, Orders: b.orders, Offset: offset, Limit: limit}
}

// hits asks the engine for the keys that match, and loads their models in
// the engine's order through SearchIndexed. It leaves out keys whose rows
// are gone, which an index that's behind the database still holds.
func (b *Builder[T]) hits(ctx context.Context, s *Searcher, ix *index, offset, limit int) ([]T, int, error) {
	hits, err := s.engine().Search(ctx, &ix.Index, b.search(offset, limit))
	if err != nil || len(hits.Keys) == 0 {
		return []T{}, hits.Total, err
	}

	q := model.Query[T]()
	if indexed, ok := any(new(T)).(interface {
		SearchIndexed(q *model.Builder[T]) *model.Builder[T]
	}); ok {
		q = q.Scope(indexed.SearchIndexed)
	}
	found, err := q.WhereIn(ix.Key.Column, hits.Keys).With(b.with...).Get(ctx)
	if err != nil {
		return []T{}, 0, err
	}
	byKey := make(map[string]T, len(found))
	for _, m := range found {
		byKey[keyString(reflect.ValueOf(m).FieldByIndex(ix.Key.Index).Interface())] = m
	}
	models := make([]T, 0, len(hits.Keys))
	for _, key := range hits.Keys {
		if m, ok := byKey[keyString(key)]; ok {
			models = append(models, m)
		}
	}

	return models, hits.Total, nil
}
