package search

import (
	"context"
	"encoding"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/db"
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
	filters []Filter
	orders  []Order
	// limit is the limit Limit set, which limited reports.
	limit   int
	limited bool
	with    []string
	options map[string]any
	// mode is how the search ranks, and minSimilarity and weights tune a
	// semantic or hybrid search, when they're set.
	mode          Mode
	minSimilarity *float64
	weights       *[2]float64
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

// Where keeps the models that pass every one of filters, which group
// comparisons with [And], [Or], and [Not]:
//
//	posts, err := search.Query[models.Post](q).
//		WhereEq("team_id", team.ID).
//		Where(search.Or(search.Eq("category", "coffee"), search.Eq("user_id", user.ID))).
//		Get(r)
func (b *Builder[T]) Where(filters ...Filter) *Builder[T] {
	c := *b
	c.filters = append(slices.Clip(b.filters), filters...)

	return &c
}

// WhereEq keeps the models whose column equals value, or, when value is nil,
// whose column is null, as [Eq] does.
func (b *Builder[T]) WhereEq(column string, value any) *Builder[T] {
	return b.Where(Eq(column, value))
}

// WhereNe keeps the models whose column isn't null and doesn't equal value,
// or, when value is nil, whose column isn't null, as [Ne] does.
func (b *Builder[T]) WhereNe(column string, value any) *Builder[T] {
	return b.Where(Ne(column, value))
}

// WhereLt keeps the models whose column is less than value.
func (b *Builder[T]) WhereLt(column string, value any) *Builder[T] {
	return b.Where(Lt(column, value))
}

// WhereLe keeps the models whose column is at most value.
func (b *Builder[T]) WhereLe(column string, value any) *Builder[T] {
	return b.Where(Le(column, value))
}

// WhereGt keeps the models whose column is greater than value.
func (b *Builder[T]) WhereGt(column string, value any) *Builder[T] {
	return b.Where(Gt(column, value))
}

// WhereGe keeps the models whose column is at least value.
func (b *Builder[T]) WhereGe(column string, value any) *Builder[T] {
	return b.Where(Ge(column, value))
}

// WhereIn keeps the models whose column equals one of values, a slice.
func (b *Builder[T]) WhereIn(column string, values any) *Builder[T] {
	return b.Where(In(column, values))
}

// WhereNotIn keeps the models whose column isn't null and equals none of
// values, a slice.
func (b *Builder[T]) WhereNotIn(column string, values any) *Builder[T] {
	return b.Where(NotIn(column, values))
}

// When applies fn to the builder if condition is true, and returns b unchanged
// otherwise. Use it for conditional filters based on user input:
//
//	posts, err := search.Query[models.Post](q).
//		When(category != "", func(b *search.Builder[models.Post]) *search.Builder[models.Post] {
//			return b.WhereEq("category", category)
//		}).
//		Get(r)
func (b *Builder[T]) When(condition bool, fn func(*Builder[T]) *Builder[T]) *Builder[T] {
	if !condition {
		return b
	}

	return fn(b)
}

func (b *Builder[T]) order(column string, desc bool) *Builder[T] {
	c := *b
	c.orders = append(slices.Clip(b.orders), Order{Column: column, Desc: desc})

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

// Limit keeps at most n models, which is positive, in [Builder.Get] and
// [Builder.Keys]. The paginators read one page instead.
func (b *Builder[T]) Limit(n int) *Builder[T] {
	c := *b
	c.limit, c.limited = n, true

	return &c
}

// With eager-loads relationships of the models a search returns, as
// model.Builder.With does, such as With("user", "comments.user").
func (b *Builder[T]) With(relations ...string) *Builder[T] {
	c := *b
	c.with = append(slices.Clip(b.with), relations...)

	return &c
}

// Options merges parameters of the engine's own into the request the search
// sends it, such as Meilisearch's facets, and returns a new Builder. They
// replace Laravel's parameters of the same name, except a filter, such as
// Meilisearch's filter or Typesense's filter_by, which the engine joins to the
// search's filters with and. Laravel pages every search, so a paging
// parameter (page, hitsPerPage, per_page, offset, limit, or top_k) makes the
// terminals return an error. The database engine ignores the others:
//
//	results, err := search.Query[models.Post](q).Options(map[string]any{"facets": []string{"user_id"}}).Raw(r)
func (b *Builder[T]) Options(options map[string]any) *Builder[T] {
	c := *b
	c.options = maps.Clone(b.options)
	if c.options == nil {
		c.options = map[string]any{}
	}
	maps.Copy(c.options, options)

	return &c
}

// Get runs the search and returns the matching models, best match first, or
// in the order of [Builder.OrderBy]. When nothing matches, it returns an
// empty non-nil slice. Without [Builder.Limit], the database engine returns
// every match, and an engine that keeps an index returns the first 1,000.
func (b *Builder[T]) Get(ctx context.Context) ([]T, error) {
	b, s, ix, err := b.prepare(ctx)
	if err != nil {
		return []T{}, err
	}
	vector, err := b.vector(ctx, s, ix)
	if err != nil {
		return []T{}, err
	}
	if s.engine() == nil {
		switch b.mode {
		case SemanticSearch:
			return b.semantic(ctx, ix, vector).When(b.limit > 0, limited[T](b.limit)).Get(ctx)
		case HybridSearch:
			keys, err := b.hybrid(ctx, ix, vector)
			if err != nil {
				return []T{}, err
			}
			if b.limit > 0 {
				keys = keys[:min(b.limit, len(keys))]
			}
			return b.load(ctx, ix, keys)
		}
		return b.database(ctx, ix).When(b.limit > 0, limited[T](b.limit)).Get(ctx)
	}
	models, _, err := b.hits(ctx, s, ix, b.request(0, b.limit, false, vector))

	return models, err
}

// Raw runs the search and returns the engine's response, decoded from JSON,
// such as the facets Meilisearch counts with Options. A text or semantic
// search returns one search's answer. A hybrid search, whose text and
// semantic searches count different matches, returns both answers under
// "results", the text search's first, with its first page on Typesense:
//
//	raw, err := search.Query[models.Post](q).Hybrid().Options(map[string]any{"facets": []string{"user_id"}}).Raw(r)
//	results := raw["results"].([]any)
//	text, semantic := results[0].(map[string]any), results[1].(map[string]any)
//
// When the key is tagged text and the terms are a key, the response leaves
// out that key's row, which the engine doesn't search, while Get puts it
// first. The database engine has no response of its own, so on it Raw
// returns an error.
func (b *Builder[T]) Raw(ctx context.Context) (map[string]any, error) {
	b, s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if s.engine() == nil {
		return nil, fmt.Errorf("search: the `database` engine runs `search.Query[%s]` as a query of the model's table, so it has no raw response; use Get, or set SEARCH_ENGINE to an engine that keeps an index", ix.Model)
	}
	vector, err := b.vector(ctx, s, ix)
	if err != nil {
		return nil, err
	}
	request := b.request(0, b.limit, false, vector)
	if keepsNone(request.Filters) {
		return map[string]any{}, nil
	}
	hits, err := s.engine().Search(ctx, &ix.Index, request)

	return hits.Raw, err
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
	b, s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	vector, err := b.vector(ctx, s, ix)
	if err != nil {
		return nil, err
	}
	if s.engine() != nil {
		keys, _, err := b.found(ctx, s, ix, b.request(0, b.limit, false, vector))
		return keys, err
	}

	switch b.mode {
	case SemanticSearch:
		return b.keysOf(ctx, ix, b.semantic(ctx, ix, vector).When(b.limit > 0, limited[T](b.limit)))
	case HybridSearch:
		keys, err := b.hybrid(ctx, ix, vector)
		if b.limit > 0 {
			keys = keys[:min(b.limit, len(keys))]
		}
		return keys, err
	}

	return b.keysOf(ctx, ix, b.database(ctx, ix).When(b.limit > 0, limited[T](b.limit)))
}

// Paginate runs the search and returns one page of the matching models
// with the number that match in all. The page links keep the request's
// query string, so the next page searches for the same terms:
//
//	posts, err := search.Query[models.Post](r.Query("q")).Paginate(r, r.Page(15))
func (b *Builder[T]) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	b, s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	vector, err := b.vector(ctx, s, ix)
	if err != nil {
		return nil, err
	}
	if s.engine() == nil {
		var paginator *pagination.Paginator[T]
		switch b.mode {
		case TextSearch:
			paginator, err = b.database(ctx, ix).Paginate(ctx, page)
		case SemanticSearch:
			paginator, err = b.semantic(ctx, ix, vector).Paginate(ctx, page)
		case HybridSearch:
			var keys []any
			if keys, err = b.hybrid(ctx, ix, vector); err == nil {
				var models []T
				if models, err = b.hybridPage(ctx, ix, keys, page, 0); err == nil {
					paginator = pagination.New(models, len(keys), page)
				}
			}
		}
		if err != nil {
			return nil, err
		}
		return paginator.WithQueryString(), nil
	}
	models, total, err := b.hits(ctx, s, ix, b.request(page.Offset(), max(page.Size, 1), true, vector))
	if err != nil {
		return nil, err
	}

	return pagination.New(models, total, page).WithQueryString(), nil
}

// SimplePaginate runs the search and returns one page of the matching
// models, reading one more model instead of counting them to tell whether
// another page follows. The page links keep the request's query string.
func (b *Builder[T]) SimplePaginate(ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	b, s, ix, err := b.prepare(ctx)
	if err != nil {
		return nil, err
	}
	vector, err := b.vector(ctx, s, ix)
	if err != nil {
		return nil, err
	}
	if s.engine() == nil {
		var paginator *pagination.SimplePaginator[T]
		switch b.mode {
		case TextSearch:
			paginator, err = b.database(ctx, ix).SimplePaginate(ctx, page)
		case SemanticSearch:
			paginator, err = b.semantic(ctx, ix, vector).SimplePaginate(ctx, page)
		case HybridSearch:
			var keys []any
			if keys, err = b.hybrid(ctx, ix, vector); err == nil {
				var models []T
				if models, err = b.hybridPage(ctx, ix, keys, page, 1); err == nil {
					paginator = pagination.NewSimple(models, page)
				}
			}
		}
		if err != nil {
			return nil, err
		}
		return paginator.WithQueryString(), nil
	}
	models, _, err := b.hits(ctx, s, ix, b.request(page.Offset(), max(page.Size, 1)+1, false, vector))
	if err != nil {
		return nil, err
	}

	return pagination.NewSimple(models, page).WithQueryString(), nil
}

// prepare returns the search with its filters checked, as [index.checkFilter]
// returns them, the application's searcher, and T's index, and checks the
// search's terms, filters, and orders.
func (b *Builder[T]) prepare(ctx context.Context) (*Builder[T], *Searcher, *index, error) {
	s := from(ctx, "search.Query")
	ix, err := s.index(reflect.TypeFor[T]())
	if err != nil {
		return nil, nil, nil, err
	}
	if strings.TrimSpace(b.terms) == "" {
		return nil, nil, nil, emptyQueryError{model: ix.Model}
	}

	var errs []error
	if b.limited && b.limit < 1 {
		errs = append(errs, fmt.Errorf("search: Limit takes a positive number of models, but the search of `%s` passed %d; pass at least 1, or remove Limit", ix.Model, b.limit))
	}
	for _, name := range slices.Sorted(maps.Keys(b.options)) {
		if slices.Contains(pagingOptions, name) {
			errs = append(errs, fmt.Errorf("search: Options sets `%s`, but Laravel pages every search itself; size the page with Limit or Paginate instead", name))
		}
	}
	checked := *b
	checked.filters = nil
	for _, f := range b.filters {
		f, err := ix.checkFilter(f)
		if f != nil {
			checked.filters = append(checked.filters, f)
		}
		errs = append(errs, err)
	}
	for _, o := range b.orders {
		errs = append(errs, ix.check(o.Column, "sort", func(f Field) bool { return f.Sort }))
	}
	errs = append(errs, b.checkMode(s, ix, db.From(ctx).Dialect()))
	if s.engine() == nil && ix.doc != nil {
		for _, f := range checked.filters {
			for _, column := range filterColumns(f) {
				errs = append(errs, ix.checkColumn(column))
			}
		}
		for _, o := range b.orders {
			errs = append(errs, ix.checkColumn(o.Column))
		}
		if !slices.ContainsFunc(ix.Text(), func(f Field) bool { return ix.columns[f.Column] }) {
			errs = append(errs, fmt.Errorf("search: the `database` engine searches `%s`'s table, which has none of the text fields of `%s`; tag a field that's also a column of `%[1]s`, or set SEARCH_ENGINE to an engine that keeps an index", ix.Model, ix.doc))
		}
	}

	return &checked, s, ix, errors.Join(errs...)
}

// pagingOptions are the engines' paging parameters, which Options may not
// set.
var pagingOptions = []string{"page", "hitsPerPage", "per_page", "offset", "limit", "top_k"}

// checkColumn returns an error unless the database engine can filter or sort
// by column, which a document struct's field names: unless the model has
// the column.
func (ix *index) checkColumn(column string) error {
	if ix.columns[column] {
		return nil
	}
	sf, _ := ix.structField(column)

	return fmt.Errorf("search: the `database` engine searches `%s`'s table, which has no column `%s` for `%s`'s `%s` field; filter and sort by fields that are columns of `%[1]s`, or set SEARCH_ENGINE to an engine that keeps an index", ix.Model, column, ix.doc, sf.Name)
}

// limited returns a function that limits a model query to n models.
func limited[T any](n int) func(q *model.Builder[T]) *model.Builder[T] {
	return func(q *model.Builder[T]) *model.Builder[T] { return q.Limit(n) }
}

// check returns an error unless a search may filter or sort on column, as
// option, the tag option that allows it, names the use, and has reports.
func (ix *index) check(column, option string, has func(Field) bool) error {
	if column == ix.Key.Column {
		return nil
	}
	f, tagged := ix.Field(column)
	if tagged && has(f) {
		return nil
	}
	if sf, ok := ix.structField(column); ok {
		return fmt.Errorf("search: a search of `%s` can't %s on `%s`, which isn't tagged `search:%q`; add `%[2]s` to the search tag of `%[6]s`'s `%[5]s` field", ix.Model, option, column, option, sf.Name, ix.tagged())
	}

	if ix.doc != nil {
		return fmt.Errorf("search: `%s` has no field for `%s`; `%s`'s SearchDocument returns a `%[1]s`, whose fields replace the model's in the index, so add the field to `%[1]s`, tagged `search:%[4]q`", ix.doc, column, ix.Model, option)
	}

	return fmt.Errorf("search: `%s` has no column `%s`", ix.tagged(), column)
}

// structField returns the field of column in the struct whose tags declare
// the index: the model, or its document struct.
func (ix *index) structField(column string) (reflect.StructField, bool) {
	for _, f := range db.Fields(ix.tagged()) {
		if f.Column == column {
			return ix.tagged().FieldByIndex(f.Index), true
		}
	}

	return reflect.StructField{}, false
}

// database returns the database engine's search: a model query of the rows
// SearchIndexed keeps whose text fields match the terms, with the search's
// filters and orders, or relevance without any, and then the key, newest
// first.
func (b *Builder[T]) database(ctx context.Context, ix *index) *model.Builder[T] {
	dialect := db.From(ctx).Dialect()
	q := b.filtered(ctx, ix).WhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
		return matching(q, ix, b.terms, dialect)
	})

	// The row whose key the terms are is the best match, unless the
	// search has orders of its own...
	if key, ok := ix.termsKey(b.terms); ok && len(b.orders) == 0 {
		q = q.OrderByRaw("case when "+dialect.Quote(ix.keyColumn())+" = ? then 0 else 1 end", key)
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

// filtered returns a model query of the rows SearchIndexed keeps that pass
// the search's filters, which prepare checked.
func (b *Builder[T]) filtered(ctx context.Context, ix *index) *model.Builder[T] {
	q := model.Query[T]()
	if indexed, ok := any(new(T)).(interface {
		SearchIndexed(q *model.Builder[T]) *model.Builder[T]
	}); ok {
		q = q.Scope(indexed.SearchIndexed)
	}
	dialect := db.From(ctx).Dialect()
	for _, f := range b.filters {
		condition, args := ix.sql(dialect, f)
		q = q.WhereRaw(condition, args...)
	}

	return q
}

// matching returns q with the condition that the row contains every word
// of the terms, in any order: each word matches one of the text fields,
// like '%word%' for text, like 'word%' for prefix, and a full-text search
// of the fulltext fields together, which leaves out the words the index
// leaves out and which SQLite matches with like instead. The words' %, _,
// and \ match as typed. The row whose key the terms are, when the key is
// tagged text, matches too.
func matching[T any](q *model.Builder[T], ix *index, terms string, dialect db.Dialect) *model.Builder[T] {
	q = q.WhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
		for _, word := range strings.Fields(terms) {
			q = q.WhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
				return matchingWord(q, ix, word, dialect)
			})
		}
		return q
	})
	if key, ok := ix.termsKey(terms); ok {
		q = q.OrWhere(ix.keyColumn(), "=", key)
	}

	return q
}

// termsKey returns the key that terms are, when the key is tagged text and
// terms parse as one of its keys. A search matches that row by equality, so
// a part of a key, such as one group of a UUID, matches nothing.
func (ix *index) termsKey(terms string) (any, bool) {
	if !slices.ContainsFunc(ix.Fields, func(f Field) bool { return f.Column == ix.Key.Column && f.Match != NoMatch }) {
		return nil, false
	}
	keys, err := ix.parseKeys([]string{strings.TrimSpace(terms)})
	if err != nil {
		return nil, false
	}

	return keys[0], true
}

// matchingWord returns q with a condition for each text field that word
// matches, joined with OR.
func matchingWord[T any](q *model.Builder[T], ix *index, word string, dialect db.Dialect) *model.Builder[T] {
	escaped := likeEscaper.Replace(word)
	var fullText []string
	for _, f := range ix.Fields {
		switch {
		case f.Match == NoMatch, !ix.columns[f.Column], f.Column == ix.Key.Column:
		case f.Match == FullText && dialect != db.SQLite:
			fullText = append(fullText, f.Column)
		case f.Match == Prefix:
			q = q.OrWhereRaw(like(dialect, ix.table+"."+f.Column), escaped+"%", likeEscape)
		default:
			q = q.OrWhereRaw(like(dialect, ix.table+"."+f.Column), "%"+escaped+"%", likeEscape)
		}
	}
	if len(fullText) > 0 {
		q = q.OrWhereGroup(func(q *model.Builder[T]) *model.Builder[T] {
			return q.WhereFullText(db.FullText{Columns: fullText, Terms: word, Mode: db.AllWords})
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
		if f.Match == FullText && ix.columns[f.Column] {
			columns = append(columns, f.Column)
		}
	}

	return columns
}

// maxHits is how many matches Get and Keys return without a limit, on an
// engine that keeps an index.
const maxHits = 1000

// request returns what the search asks an engine for the matches from
// offset, at most limit of them, or maxHits without a limit. count asks for
// the number that match in all, and vector is the terms' embedding for a
// semantic or hybrid search.
func (b *Builder[T]) request(offset, limit int, count bool, vector db.Vector) Request {
	if limit <= 0 {
		limit = maxHits
	}
	filters := make([]Filter, len(b.filters))
	for i, f := range b.filters {
		filters[i] = indexed(f)
	}

	request := Request{Terms: b.terms, Mode: b.mode, Vector: vector, Filters: filters, Orders: b.orders, Offset: offset, Limit: limit, Count: count, Options: b.options}
	if b.mode != TextSearch {
		request.MinSimilarity = b.similarity()
	}
	if b.mode == HybridSearch {
		request.TextWeight, request.SemanticWeight = b.weighed()
	}

	return request
}

// hits asks the engine for the keys that match, as [Builder.found] does, and
// loads their models in that order through SearchIndexed and With. It
// leaves out keys whose rows are gone, which an index that's behind the
// database still holds.
func (b *Builder[T]) hits(ctx context.Context, s *Searcher, ix *index, request Request) ([]T, int, error) {
	keys, total, err := b.found(ctx, s, ix, request)
	if err != nil {
		return []T{}, 0, err
	}
	models, err := b.load(ctx, ix, keys)

	return models, total, err
}

// found returns the keys of the matches that request asks the engine for,
// and the number that match in all. When the key is tagged text and a text
// or hybrid search's terms are a key, the row with that key matches, as on
// the database engine, if SearchIndexed keeps it and its document passes
// the filters, and the engine finds the other matches, which leave it out.
// The row comes first, or where the search's orders put it. The engine
// never searches the key, so a part of a key matches nothing.
func (b *Builder[T]) found(ctx context.Context, s *Searcher, ix *index, request Request) ([]any, int, error) {
	if keepsNone(request.Filters) {
		return []any{}, 0, nil
	}
	key, d, err := b.keyMatch(ctx, ix, request)
	if err != nil {
		return nil, 0, err
	}
	if key != nil {
		request.Filters = append(slices.Clip(request.Filters), indexed(Ne(ix.Key.Column, key)))
	}
	if key != nil && len(request.Orders) > 0 {
		return b.placed(ctx, s, ix, request, key, d)
	}
	first, limit := key != nil && request.Offset == 0, request.Limit
	if key != nil {
		if first {
			limit--
		} else {
			request.Offset--
		}
	}
	keys, total := []any{}, 0
	if limit > 0 || request.Count {
		request.Limit = max(limit, 1)
		hits, err := s.engine().Search(ctx, &ix.Index, request)
		if err != nil {
			return nil, 0, err
		}
		if keys, err = ix.parseKeys(hits.Keys); err != nil {
			return nil, 0, err
		}
		keys, total = keys[:min(len(keys), limit)], hits.Total
	}
	if key != nil {
		total++
	}
	if first {
		keys = append([]any{key}, keys...)
	}

	return keys, total, nil
}

// keepsNone reports whether one of filters keeps no document, as an empty
// Or does.
func keepsNone(filters []Filter) bool {
	return slices.ContainsFunc(filters, func(f Filter) bool {
		anyOf, ok := f.(Any)
		return ok && len(anyOf) == 0
	})
}

// keyMatch returns the key that a text or hybrid search's terms are, with
// its row's document, when the key is tagged text and SearchIndexed keeps
// the row with that key, and its document passes request's filters, or else
// nil.
func (b *Builder[T]) keyMatch(ctx context.Context, ix *index, request Request) (any, Document, error) {
	key, ok := ix.termsKey(b.terms)
	if !ok || request.Mode == SemanticSearch {
		return nil, Document{}, nil
	}
	found, err := b.load(ctx, ix, []any{key})
	if err != nil || len(found) == 0 {
		return nil, Document{}, err
	}
	d, err := ix.documentFor(ctx, reflect.ValueOf(found[0]))
	if err != nil || !d.Passes(request.Filters) {
		return nil, Document{}, err
	}

	return key, d, nil
}

// placed returns the keys of the matches that request asks the engine for,
// which leaves out key, with key's row, whose document is d, where the
// search's orders put it among them, and the number that match in all.
// It reads the engine's matches up to the end of the page and compares
// their rows' documents with d, ties newest key first, as on the database
// engine.
func (b *Builder[T]) placed(ctx context.Context, s *Searcher, ix *index, request Request, key any, d Document) ([]any, int, error) {
	offset, end := request.Offset, request.Offset+request.Limit
	request.Offset, request.Limit = 0, end
	hits, err := s.engine().Search(ctx, &ix.Index, request)
	if err != nil {
		return nil, 0, err
	}
	keys, err := ix.parseKeys(hits.Keys)
	if err != nil {
		return nil, 0, err
	}
	rows, err := model.Query[T]().WhereIn(ix.keyColumn(), keys).Get(ctx)
	if err != nil {
		return nil, 0, err
	}
	documents := make(map[string]Document, len(rows))
	for _, row := range rows {
		if documents[keyString(reflect.ValueOf(row).FieldByIndex(ix.Key.path).Interface())], err = ix.documentFor(ctx, reflect.ValueOf(row)); err != nil {
			return nil, 0, err
		}
	}
	at := slices.IndexFunc(keys, func(k any) bool {
		other, ok := documents[keyString(k)]
		return ok && sortsBefore(request.Orders, d, key, other, k)
	})
	if at < 0 {
		at = len(keys)
	}
	keys = slices.Insert(keys, at, key)

	return keys[min(offset, len(keys)):min(end, len(keys))], hits.Total + 1, nil
}

// sortsBefore reports whether the document a, with key aKey, comes before b,
// with key bKey, in orders, and then the key, newest first, with a missing
// value first.
func sortsBefore(orders []Order, a Document, aKey any, b Document, bKey any) bool {
	for _, o := range orders {
		var c int
		switch x, y := a.Values[o.Column], b.Values[o.Column]; {
		case x == nil && y == nil:
		case x == nil:
			c = -1
		case y == nil:
			c = 1
		default:
			c = compareValues(x, y)
		}
		if o.Desc {
			c = -c
		}
		if c != 0 {
			return c < 0
		}
	}

	return compareKeys(aKey, bKey) > 0
}

// load returns the models with keys in their order, through SearchIndexed
// and With, leaving out the keys whose rows are gone.
func (b *Builder[T]) load(ctx context.Context, ix *index, keys []any) ([]T, error) {
	if len(keys) == 0 {
		return []T{}, nil
	}
	q := model.Query[T]()
	if indexed, ok := any(new(T)).(interface {
		SearchIndexed(q *model.Builder[T]) *model.Builder[T]
	}); ok {
		q = q.Scope(indexed.SearchIndexed)
	}
	found, err := q.WhereIn(ix.keyColumn(), keys).With(b.with...).Get(ctx)
	if err != nil {
		return []T{}, err
	}
	byKey := make(map[string]T, len(found))
	for _, m := range found {
		byKey[keyString(reflect.ValueOf(m).FieldByIndex(ix.Key.path).Interface())] = m
	}
	models := make([]T, 0, len(keys))
	for _, key := range keys {
		if m, ok := byKey[keyString(key)]; ok {
			models = append(models, m)
		}
	}

	return models, nil
}

// parseKeys returns the keys an engine found, which it returns as text, as
// the model's key type holds them.
func (ix *index) parseKeys(texts []string) ([]any, error) {
	keys := make([]any, len(texts))
	for i, text := range texts {
		key := reflect.New(ix.Key.goType)
		var err error
		switch k := key.Interface().(type) {
		case encoding.TextUnmarshaler:
			err = k.UnmarshalText([]byte(text))
		default:
			switch key.Elem().Kind() {
			case reflect.String:
				key.Elem().SetString(text)
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				var n int64
				if n, err = strconv.ParseInt(text, 10, 64); err == nil {
					key.Elem().SetInt(n)
				}
			case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				var n uint64
				if n, err = strconv.ParseUint(text, 10, 64); err == nil {
					key.Elem().SetUint(n)
				}
			default:
				err = fmt.Errorf("it's a %s", ix.Key.goType)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("search: the engine found the key %q in index %s, which isn't a key of %s: %w", text, ix.Name, ix.Model, err)
		}
		keys[i] = key.Elem().Interface()
	}

	return keys, nil
}
