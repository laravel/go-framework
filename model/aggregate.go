package model

import (
	"context"
	"fmt"
	"reflect"
	"strconv"

	"go.laravel.com/db"
	"go.laravel.com/internal/queryarg"
)

// An aggregateLoad is an aggregate of a relationship's rows to load into
// the field tagged for it, of the rows that query keeps when it isn't nil.
type aggregateLoad struct {
	relation, fn, column string
	query                constraint
}

// WithCount populates each model's count field (tagged model:"count" and named
// after the relationship plus Count) without loading the related models:
//
//	type Post struct {
//		// ...
//		Comments      []Comment `json:"comments,omitzero" model:"has_many"`
//		CommentsCount *int      `json:"comments_count,omitzero" model:"count"`
//	}
//
//	posts, err := model.Query[Post]().WithCount("comments").Get(ctx)
//
// Using *int with omitzero leaves the count out of JSON when it wasn't loaded,
// while a loaded count of 0 still encodes as 0. Plain integer fields are also
// supported.
//
// WithCount panics if any relation does not exist, is a morph_to relationship,
// or has no matching count field on T.
func (b *Builder[T]) WithCount(relations ...string) *Builder[T] {
	c := b
	for _, relation := range relations {
		c = c.withAggregate(relation, "count", "", nil)
	}

	return c
}

// WithCountWhere populates each model's count field for relation like
// [Builder.WithCount], counting only related models that match query's
// clauses, such as approved comments.
func (b *Builder[T]) WithCountWhere[R any](relation string, query func(*Builder[R]) *Builder[R]) *Builder[T] {
	b.schema.aggregated(relation, "count", "")
	checkRelated[R](b.schema, relation, "WithCountWhere")

	return b.withAggregate(relation, "count", "", constrain(query))
}

// WithSum computes the sum of column across each model's related rows without
// loading them and stores the result in the field tagged
// model:"sum=relation.column":
//
//	type User struct {
//		// ...
//		Posts      []Post `json:"posts,omitzero" model:"has_many"`
//		PostsVotes *int64 `json:"posts_votes,omitzero" model:"sum=posts.votes"`
//	}
//
//	users, err := model.Query[User]().WithSum("posts", "votes").Get(ctx)
//
// Models with no related rows receive nil for a pointer field (or 0 for a value
// field).
func (b *Builder[T]) WithSum(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "sum", column, nil)
}

// WithAvg computes the average of column across each model's related rows and
// stores the result in the field tagged model:"avg=relation.column". Use a
// pointer type such as *float64 when a model may have no related rows, in
// which case the field remains nil.
func (b *Builder[T]) WithAvg(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "avg", column, nil)
}

// WithMin computes the minimum value of column across each model's related
// rows and stores the result in the field tagged model:"min=relation.column".
// Use a pointer field when a model may have no related rows so it remains nil.
func (b *Builder[T]) WithMin(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "min", column, nil)
}

// WithMax computes the maximum value of column across each model's related
// rows and stores the result in the field tagged model:"max=relation.column".
// Use a pointer field when a model may have no related rows so it remains nil.
func (b *Builder[T]) WithMax(relation, column string) *Builder[T] {
	return b.withAggregate(relation, "max", column, nil)
}

// WithExists populates each model's boolean field (*bool or bool) tagged
// model:"exists=relation" indicating whether at least one related row exists,
// without loading the related models. Using *bool with omitzero leaves the
// field out of JSON when unloaded while still encoding false when loaded.
func (b *Builder[T]) WithExists(relations ...string) *Builder[T] {
	c := b
	for _, relation := range relations {
		c = c.withAggregate(relation, "exists", "", nil)
	}

	return c
}

// LoadCount populates count fields on an already-loaded model, as described by
// [Builder.WithCount]:
//
//	user, err := model.Find[User](ctx, r.PathValue("user"))
//	if err != nil {
//		return web.Fail(err)
//	}
//	err = model.LoadCount(ctx, &user, "posts")
//
// When querying multiple models, prefer [Builder.WithCount] to load counts in
// a single query.
func LoadCount[T any](ctx context.Context, m *T, relations ...string) error {
	return query[T]().WithCount(relations...).load(ctx, values(m))
}

// LoadExists populates model:"exists=relation" fields on an already-loaded
// model, as described by [Builder.WithExists].
func LoadExists[T any](ctx context.Context, m *T, relations ...string) error {
	return query[T]().WithExists(relations...).load(ctx, values(m))
}

// LoadSum populates the model:"sum=relation.column" field on an already-loaded
// model, as described by [Builder.WithSum]:
//
//	err := model.LoadSum(ctx, &user, "posts", "votes")
func LoadSum[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithSum(relation, column).load(ctx, values(m))
}

// LoadAvg populates the model:"avg=relation.column" field on an already-loaded
// model, as described by [Builder.WithAvg].
func LoadAvg[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithAvg(relation, column).load(ctx, values(m))
}

// LoadMin populates the model:"min=relation.column" field on an already-loaded
// model, as described by [Builder.WithMin].
func LoadMin[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithMin(relation, column).load(ctx, values(m))
}

// LoadMax populates the model:"max=relation.column" field on an already-loaded
// model, as described by [Builder.WithMax].
func LoadMax[T any](ctx context.Context, m *T, relation, column string) error {
	return query[T]().WithMax(relation, column).load(ctx, values(m))
}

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
		panic(fmt.Sprintf("model: %s's %s has no count field: add %sCount *int `json:\"%s_count,omitzero\" model:\"count\"`", s.name, name, r.fieldName, name))
	}
	tag := fn + "=" + name
	if column != "" {
		tag += "." + column
	}
	panic(fmt.Sprintf("model: %s has no field for the %s of its %s: add a field tagged model:%q", s.name, fn, name, tag))
}

// An inlinedAggregate is a correlatable aggregate folded into the parent model
// query's SELECT list, paired with the model field it populates.
type inlinedAggregate struct {
	alias string
	field aggregateField
	local field
}

// prepareAggregates folds correlatable exists, min, and max aggregates into q's
// SELECT list when b is a plain model query, returning the updated query, the
// inlined aggregate descriptors, and the remaining eager loaders.
func (b *Builder[T]) prepareAggregates(ctx context.Context, q *db.Query) (*db.Query, []inlinedAggregate, loading) {
	if len(b.loading.aggregates) == 0 || b.nonInline {
		return q, nil, b.loading
	}

	var inlined []inlinedAggregate
	var remaining []aggregateLoad
	nextAlias := 0
	for _, a := range b.loading.aggregates {
		r, f := b.schema.aggregated(a.relation, a.fn, a.column)
		related := schemaFor(r.related)
		k := r.keys(b.schema, related)
		sub := correlatedAggregate(ctx, b.schema, r, related, k, a)
		if sub == nil {
			remaining = append(remaining, a)
			continue
		}

		var alias string
		for {
			candidate := "laravel_aggregate_" + strconv.Itoa(nextAlias)
			nextAlias++
			if _, taken := b.schema.fieldByColumn[candidate]; !taken {
				alias = candidate
				break
			}
		}
		if a.fn == "exists" {
			q = q.SelectExists(sub, alias)
		} else {
			q = q.SelectSub(sub, alias)
		}

		inlined = append(inlined, inlinedAggregate{
			alias: alias,
			field: f,
			local: b.schema.keyField(k.local, r),
		})
	}

	if len(inlined) == 0 {
		return q, nil, b.loading
	}

	return q, inlined, loading{loads: b.loading.loads, aggregates: remaining}
}

// getInlined runs q with inlined aggregate columns, scans each row into T and
// copies every inlined aggregate value onto its target field.
func (b *Builder[T]) getInlined(ctx context.Context, q *db.Query, inlined []inlinedAggregate) ([]T, error) {
	extra := make([]reflect.StructField, len(inlined))
	for i, inl := range inlined {
		extra[i] = reflect.StructField{
			Name: "LaravelAggregate" + strconv.Itoa(i),
			Type: reflect.PointerTo(inl.field.scanType(true)),
			Tag:  reflect.StructTag(`db:"` + inl.alias + `"`),
		}
	}

	rows := reflect.New(reflect.SliceOf(b.schema.rowType(b.schema.typ, extra...))).Elem()
	if err := q.GetInto(ctx, rows.Addr().Interface()); err != nil {
		return nil, err
	}

	models := make([]T, rows.Len())
	for i := range rows.Len() {
		row := rows.Index(i)
		m := b.schema.fromRow(row)
		for j, inl := range inlined {
			_, hasKey := keyValue(inl.local.Value(m))
			inl.field.set(m, row.Field(b.schema.extraField+j).Elem(), hasKey)
		}
		models[i] = m.Interface().(T)
	}

	return models, nil
}

// correlatedAggregate returns nil for aggregates that need a grouped query.
func correlatedAggregate(ctx context.Context, parent *schema, r *relation, related *schema, k keys, a aggregateLoad) *db.Query {
	if r.ofMany != nil || r.kind == belongsTo {
		return nil
	}

	outerLocal := parent.table + "." + k.local
	shadows := r.shadowsOuter(parent, related, parent.table)

	switch a.fn {
	case "exists":
		q := r.rows(parent, related, nil)
		if a.query != nil {
			q, _ = a.query(q)
		}
		// Selecting 1 makes every row of a distinct query the same, so a limit or
		// an offset would count one row.
		if queryarg.Limited(q) && queryarg.Distinct(q) {
			return nil
		}
		if shadows {
			return existsSubquery(outerLocal, q.LimitPer(k.remote).Reselect(k.remote+" as laravel_key").Reorder())
		}

		return q.Reselect().SelectRaw("1").WhereColumn(k.remote, "=", outerLocal).Reorder()

	case "min", "max":
		switch r.kind {
		case hasOne, hasMany, morphOne, morphMany:
		default:
			return nil
		}
		if a.query != nil {
			return nil
		}
		q, complexScope := r.scopedQuery(r.base(parent, related), related)
		if complexScope || queryarg.Limited(q) {
			return nil
		}

		col := related.column(a.column)
		keyCol, valCol := k.remote, col
		if shadows {
			inner := q.Reselect(k.remote+" as laravel_key", col+" as laravel_value").Reorder()
			q = db.TableSub(inner, "laravel_agg")
			keyCol, valCol = "laravel_agg.laravel_key", "laravel_agg.laravel_value"
		} else {
			q = q.Reorder()
		}

		return extremeQuery(q.WhereColumn(keyCol, "=", outerLocal), db.From(ctx).Dialect(), a.fn, keyCol, valCol, "")

	default:
		return nil
	}
}

// extremeQuery projects the minimum or maximum value of valCol from q. On
// MySQL and MariaDB, an ordered LIMIT 1 query lets the optimizer use an index
// on (keyCol, valCol) rather than scanning every matching row.
func extremeQuery(q *db.Query, dialect db.Dialect, fn, keyCol, valCol, alias string) *db.Query {
	suffix := ""
	if alias != "" {
		suffix = " as " + alias
	}
	if dialect == db.MySQL || dialect == db.MariaDB {
		q = q.Reselect(valCol + suffix).WhereNotNull(valCol)
		if fn == "max" {
			return q.OrderByDesc(keyCol).OrderByDesc(valCol).Limit(1)
		}

		return q.OrderBy(keyCol).OrderBy(valCol).Limit(1)
	}

	return q.Reselect().SelectRaw(fn + "(" + dialect.Quote(valCol) + ")" + suffix)
}

// A correlated exists query returns a boolean. A grouped one counts rows.
func (f aggregateField) scanType(correlated bool) reflect.Type {
	switch {
	case f.fn == "exists" && correlated:
		return reflect.TypeFor[bool]()
	case f.fn == "exists" || f.fn == "count":
		return reflect.TypeFor[int64]()
	}

	return f.valueType
}

func (f aggregateField) set(m, value reflect.Value, hasKey bool) {
	target := m.FieldByIndex(f.index)
	target.SetZero()
	switch {
	case f.fn == "count" && value.IsValid():
		value = value.Convert(f.valueType)
	case f.fn == "count":
		value = reflect.Zero(f.valueType)
	case f.fn == "exists" && hasKey:
		exists := value.IsValid() && !value.IsZero()
		value = reflect.ValueOf(exists).Convert(f.valueType)
	}
	if !value.IsValid() {
		return
	}
	if target.Kind() == reflect.Pointer {
		target.Set(reflect.New(f.valueType))
		target = target.Elem()
	}
	target.Set(value)
}

// loadAggregate reads the aggregate of every model's related rows in one
// query, and sets each model's field for it. A model without related rows
// counts 0, and holds the zero value of another aggregate's field.
func (s *schema) loadAggregate(ctx context.Context, models []reflect.Value, a aggregateLoad) error {
	r, f := s.aggregated(a.relation, a.fn, a.column)
	related := schemaFor(r.related)
	k := r.keys(s, related)
	local := s.keyField(k.local, r)
	sub := correlatedAggregate(ctx, s, r, related, k, a)
	scanType := f.scanType(sub != nil)

	values := map[string]reflect.Value{}
	keys := keysOf(models, local)
	single := sub != nil && len(keys) == 1
	switch {
	case single && a.fn == "exists":
		q := r.rows(s, related, nil).Where(k.remote, "=", keys[0])
		if a.query != nil {
			q, _ = a.query(q)
		}
		found, err := q.Reorder().Exists(ctx)
		if err != nil {
			return err
		}
		values[keyString(keys[0])] = reflect.ValueOf(found)

	case single:
		base := r.scoped(r.base(s, related), related).Where(k.remote, "=", keys[0]).Reorder()
		q := extremeQuery(base, db.From(ctx).Dialect(), a.fn, k.remote, related.column(a.column), "laravel_value")
		rows := reflect.New(reflect.SliceOf(reflect.StructOf([]reflect.StructField{
			{Name: "LaravelValue", Type: reflect.PointerTo(scanType), Tag: `db:"laravel_value"`},
		}))).Elem()
		if err := q.GetInto(ctx, rows.Addr().Interface()); err != nil {
			return err
		}
		if rows.Len() > 0 && !rows.Index(0).Field(0).IsNil() {
			values[keyString(keys[0])] = rows.Index(0).Field(0).Elem()
		}

	case len(keys) > 0:
		rows := reflect.New(reflect.SliceOf(reflect.StructOf([]reflect.StructField{
			{Name: "LaravelParent", Type: reflect.TypeFor[any](), Tag: `db:"laravel_parent"`},
			{Name: "LaravelValue", Type: reflect.PointerTo(scanType), Tag: `db:"laravel_value"`},
		}))).Elem()

		var q *db.Query
		if sub != nil {
			parentLocal := s.table + "." + k.local
			q = db.Table(s.table).Select(parentLocal+" as laravel_parent").WhereIn(parentLocal, keys)
			if a.fn == "exists" {
				q = q.SelectExists(sub, "laravel_value")
			} else {
				q = q.SelectSub(sub, "laravel_value")
			}
			if k.local != s.key.Column {
				q = q.GroupBy(parentLocal)
			}
		} else {
			fn, column := "count", "*"
			if a.fn != "count" && a.fn != "exists" {
				fn, column = a.fn, related.column(a.column)
			}
			q = r.rows(s, related, keys).WhereIn(k.remote, keys).LimitPer(k.remote)
			if a.query != nil {
				q, _ = a.query(q)
			}
			source, key, value := r.aggregatedRows(s, related, q, column)
			q = source.Select(key+" as laravel_parent", fn+"("+value+") as laravel_value").GroupBy(key)
		}
		if err := q.GetInto(ctx, rows.Addr().Interface()); err != nil {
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
		var value reflect.Value
		key, hasKey := keyValue(local.Value(m))
		if hasKey {
			value = values[keyString(key)]
		}
		f.set(m, value, hasKey)
	}

	return nil
}
