package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/internal/apispec"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/web"
)

// Sort represents a single parsed sort directive from the ?sort= query
// parameter (for example, "-created_at" parses as Field: "created_at", Desc: true).
type Sort struct {
	Field string
	Desc  bool
}

// Query holds validated filter, sort, and include parameters parsed from an
// incoming API request for resource type R. Declare Query[R] as the second
// argument of a handler wrapped with [With], or parse it directly with
// [ParseQuery]:
//
//	func Index(r *web.Request, q api.Query[ProjectResource]) (*pagination.Paginator[ProjectResource], error) {
//		return api.Apply(q, model.Query[models.Project]()).Paginate(r, r.Page(25))
//	}
type Query[R any] struct {
	filters     map[string]string
	filterOrder []string
	sorts       []Sort
	includes    []string
}

func (Query[R]) apiQueryResourceType() reflect.Type {
	return reflect.TypeFor[R]()
}

func (Query[R]) parseAPIInput(r *web.Request, meta *endpointMeta) (any, error) {
	var custom []string
	if meta != nil {
		custom = meta.customFilterNames()
	}
	return parseQueryWithCustom[R](r, custom)
}

// Filter returns the raw query value for filter name and whether it was sent.
func (q Query[R]) Filter(name string) (string, bool) {
	v, ok := q.filters[name]
	return v, ok
}

// Filters returns a copy of every filter[name]=value parameter sent on the
// request.
func (q Query[R]) Filters() map[string]string {
	return maps.Clone(q.filters)
}

// Sorts returns the parsed sort clauses in the order requested.
func (q Query[R]) Sorts() []Sort {
	return slices.Clone(q.sorts)
}

// Includes returns the requested direct relationship names in order.
func (q Query[R]) Includes() []string {
	return slices.Clone(q.includes)
}

// HasInclude reports whether the request asked to include name. It panics if R
// does not declare an api:"includable" field named name.
func (q Query[R]) HasInclude(name string) bool {
	meta := mustResourceMeta(reflect.TypeFor[R]())
	if _, ok := meta.includeByName(name); !ok {
		panic(fmt.Sprintf("api: %s has no api:\"includable\" field named %q", meta.resType.Name(), name))
	}
	return slices.Contains(q.includes, name)
}

// ParseQuery parses and validates ?filter[...], ?sort=, and ?include= from r
// against resource type R's api tags. Invalid syntax, unknown filters, invalid
// filter values, unknown sorts, unknown includes, or nested dotted includes
// return a 400 Bad Request error.
func ParseQuery[R any](r *web.Request) (Query[R], error) {
	return parseQueryWithCustom[R](r, nil)
}

func parseQueryWithCustom[R any](r *web.Request, customFilters []string) (Query[R], error) {
	meta, err := resourceMetaFor(reflect.TypeFor[R]())
	if err != nil {
		return Query[R]{}, err
	}
	return parseQueryValues[R](meta, r.URL.Query(), customFilters)
}

func parseQueryValues[R any](meta *resourceMeta, values url.Values, customFilters []string) (Query[R], error) {
	var q Query[R]

	keys := slices.Sorted(maps.Keys(values))
	for _, key := range keys {
		vals := values[key]
		if key == "filter" {
			return Query[R]{}, badRequest("Filter parameters must name a field, such as filter[status]=active.")
		}
		if strings.HasPrefix(key, "filter[") {
			if !strings.HasSuffix(key, "]") {
				return Query[R]{}, badRequestf("Invalid filter parameter %q.", key)
			}
			name := key[len("filter[") : len(key)-1]
			if name == "" || strings.ContainsAny(name, "[]") {
				return Query[R]{}, badRequestf("Invalid filter parameter %q.", key)
			}
			if len(vals) != 1 {
				return Query[R]{}, badRequestf("Filter %q accepts a single value.", name)
			}
			if !slices.Contains(customFilters, name) {
				field, ok := meta.filters[name]
				if !ok {
					allowed := allowedFilterNames(meta.filterOrd, customFilters)
					if len(allowed) == 0 {
						return Query[R]{}, badRequestf("Filtering by %q is not allowed.", name)
					}
					return Query[R]{}, badRequestf("Filtering by %q is not allowed. Allowed filters: %s.", name, strings.Join(allowed, ", "))
				}
				if _, ok := apispec.ParseColumnValue(field.column.Type, vals[0]); !ok {
					return Query[R]{}, badRequestf("Invalid value %q for filter %q.", vals[0], name)
				}
			}
			if q.filters == nil {
				q.filters = map[string]string{}
			}
			q.filters[name] = vals[0]
			q.filterOrder = append(q.filterOrder, name)
		}
	}

	if rawSorts, present := values["sort"]; present {
		sorts, err := parseSorts(meta, rawSorts)
		if err != nil {
			return Query[R]{}, err
		}
		q.sorts = sorts
	}

	if rawIncludes, present := values["include"]; present {
		includes, err := parseIncludes(meta, rawIncludes)
		if err != nil {
			return Query[R]{}, err
		}
		q.includes = includes
	}

	return q, nil
}

func allowedFilterNames(declared, custom []string) []string {
	allowed := slices.Clone(declared)
	for _, name := range custom {
		if !slices.Contains(allowed, name) {
			allowed = append(allowed, name)
		}
	}
	slices.Sort(allowed)
	return allowed
}

func parseSorts(meta *resourceMeta, rawValues []string) ([]Sort, error) {
	if len(rawValues) > 1 {
		return nil, badRequest("Pass multiple sort fields as a comma-separated list, such as sort=-created_at,name.")
	}
	raw := strings.TrimSpace(rawValues[0])
	if raw == "" {
		return nil, nil
	}

	var out []Sort
	seen := map[string]bool{}
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		desc := false
		if strings.HasPrefix(part, "-") {
			desc = true
			part = part[1:]
		}
		if part == "" {
			return nil, badRequest("Sort parameter contains an empty field name.")
		}
		if _, ok := meta.sorts[part]; !ok {
			if len(meta.sortOrd) == 0 {
				return nil, badRequestf("Sorting by %q is not allowed.", part)
			}
			return nil, badRequestf("Sorting by %q is not allowed. Allowed sorts: %s.", part, strings.Join(meta.sortOrd, ", "))
		}
		if seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, Sort{Field: part, Desc: desc})
	}

	return out, nil
}

func parseIncludes(meta *resourceMeta, rawValues []string) ([]string, error) {
	if len(rawValues) > 1 {
		return nil, badRequest("Pass multiple includes as a comma-separated list, such as include=owner,deployments.")
	}
	raw := strings.TrimSpace(rawValues[0])
	if raw == "" {
		return nil, nil
	}

	var out []string
	seen := map[string]bool{}
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, badRequest("Include parameter contains an empty relationship name.")
		}
		if strings.Contains(part, ".") {
			return nil, badRequestf("Nested include %q is not supported; request direct relationships only.", part)
		}
		if _, ok := meta.includeByName(part); !ok {
			allowed := meta.includeNames()
			if len(allowed) == 0 {
				return nil, badRequestf("Including %q is not allowed.", part)
			}
			return nil, badRequestf("Including %q is not allowed. Allowed includes: %s.", part, strings.Join(allowed, ", "))
		}
		if seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}

	return out, nil
}

type includeConstraint struct {
	applyLoad func(ctx context.Context, modelPtr any, limit int) error
}

// Includes holds validated ?include= relationship names for single-record
// endpoints such as Show. Declare Includes[R] as the second argument of a
// handler wrapped with [With], or parse it directly with [ParseIncludes]:
//
//	func Show(r *web.Request, inc api.Includes[ProjectResource]) (*ProjectResource, error) {
//		project, err := model.FromRoute[models.Project](r)
//		if err != nil {
//			return nil, err
//		}
//		return api.Load(r, inc, &project)
//	}
type Includes[R any] struct {
	names       []string
	constraints map[string]includeConstraint
}

func (Includes[R]) apiIncludesResourceType() reflect.Type {
	return reflect.TypeFor[R]()
}

func (Includes[R]) parseAPIInput(r *web.Request, _ *endpointMeta) (any, error) {
	return ParseIncludes[R](r)
}

// ParseIncludes parses and validates ?include= from r against resource type
// R's api:"includable" fields, returning a 400 Bad Request error on unknown or
// nested includes, or when filter or sort parameters are passed.
func ParseIncludes[R any](r *web.Request) (Includes[R], error) {
	meta, err := resourceMetaFor(reflect.TypeFor[R]())
	if err != nil {
		return Includes[R]{}, err
	}
	values := r.URL.Query()
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if key == "sort" || key == "filter" || strings.HasPrefix(key, "filter[") {
			return Includes[R]{}, badRequestf("Query parameter %q is not supported on this endpoint; only include is accepted.", key)
		}
	}
	raw, present := values["include"]
	if !present {
		return Includes[R]{}, nil
	}
	names, err := parseIncludes(meta, raw)
	if err != nil {
		return Includes[R]{}, err
	}
	return Includes[R]{names: names}, nil
}

// Names returns the requested direct relationship names in order.
func (inc Includes[R]) Names() []string {
	return slices.Clone(inc.names)
}

// Has reports whether the request asked to include name. It panics if R does
// not declare an api:"includable" field named name.
func (inc Includes[R]) Has(name string) bool {
	meta := mustResourceMeta(reflect.TypeFor[R]())
	if _, ok := meta.includeByName(name); !ok {
		panic(fmt.Sprintf("api: %s has no api:\"includable\" field named %q", meta.resType.Name(), name))
	}
	return slices.Contains(inc.names, name)
}

// Constrain attaches query clauses (such as tenant scoping, authorization
// filters, or ordering) to an included relationship. Clauses run only when
// the client requested that include.
func (inc Includes[R]) Constrain[Rel any](name string, fn func(*model.Builder[Rel]) *model.Builder[Rel]) Includes[R] {
	meta := mustResourceMeta(reflect.TypeFor[R]())
	field, ok := meta.includeByName(name)
	if !ok {
		panic(fmt.Sprintf("api: %s has no api:\"includable\" field named %q", meta.resType.Name(), name))
	}

	cp := Includes[R]{
		names:       slices.Clone(inc.names),
		constraints: maps.Clone(inc.constraints),
	}
	if cp.constraints == nil {
		cp.constraints = map[string]includeConstraint{}
	}
	cp.constraints[name] = includeConstraint{
		applyLoad: func(ctx context.Context, modelPtr any, limit int) error {
			return loadConstrained(ctx, modelPtr, field.relation, limit, fn)
		},
	}

	return cp
}

// Load eager-loads every relationship requested in inc onto m (enforcing
// per-parent limits and any [Includes.Constrain] callbacks) and projects m
// into *R.
func Load[R ResourceOf[M], M any](ctx context.Context, inc Includes[R], m *M) (*R, error) {
	meta, err := resourceMetaFor(reflect.TypeFor[R]())
	if err != nil {
		return nil, err
	}

	for _, name := range inc.names {
		field, ok := meta.includeByName(name)
		if !ok {
			return nil, badRequestf("Including %q is not allowed.", name)
		}
		limit := 0
		if field.limit > 0 {
			limit = field.limit + 1
		}
		if c, has := inc.constraints[name]; has && c.applyLoad != nil {
			if err := c.applyLoad(ctx, m, limit); err != nil {
				return nil, err
			}
		} else if limit > 0 {
			if err := apispec.LoadRelationLimit(ctx, m, field.relation, limit); err != nil {
				return nil, err
			}
		} else {
			if err := model.Load(ctx, m, field.relation); err != nil {
				return nil, err
			}
		}
	}

	if err := checkIncludeLimits(meta, inc.names, []M{*m}); err != nil {
		return nil, err
	}

	res := projectAs[R](meta, reflect.ValueOf(*m), inc.names, true)
	return &res, nil
}

func loadConstrained[Rel any](ctx context.Context, modelPtr any, relation string, limit int, fn func(*model.Builder[Rel]) *model.Builder[Rel]) error {
	return apispec.LoadRelationWhere(
		ctx,
		modelPtr,
		relation,
		reflect.TypeFor[*model.Builder[Rel]](),
		func(b any) any {
			return fn(b.(*model.Builder[Rel]))
		},
		limit,
	)
}

// ResourceQuery applies validated filters, sorts, and bounded includes from a
// [Query] onto a [*model.Builder] and projects the loaded models into R.
type ResourceQuery[R ResourceOf[M], M any] struct {
	query         Query[R]
	builder       *model.Builder[M]
	meta          *resourceMeta
	customFilters map[string]func(*model.Builder[M], string) *model.Builder[M]
	constraints   map[string]func(*model.Builder[M], int) *model.Builder[M]
}

// Apply binds parsed query parameters q onto model query b, returning a
// [*ResourceQuery] ready for custom filters, include constraints, and
// execution with [ResourceQuery.Get], [ResourceQuery.First],
// [ResourceQuery.Paginate], [ResourceQuery.SimplePaginate], or
// [ResourceQuery.CursorPaginate].
func Apply[R ResourceOf[M], M any](q Query[R], b *model.Builder[M]) *ResourceQuery[R, M] {
	return &ResourceQuery[R, M]{
		query:   q,
		builder: b,
		meta:    mustResourceMeta(reflect.TypeFor[R]()),
	}
}

// Filter registers a custom filter callback for filter[name]=value, allowing
// computed or search filters (or overriding the default equality filter for a
// column):
//
//	api.Apply(q, model.Query[models.Project]()).
//		Filter("search", func(b *model.Builder[models.Project], term string) *model.Builder[models.Project] {
//			return b.Where("name", "like", "%"+term+"%")
//		})
func (rq *ResourceQuery[R, M]) Filter(name string, fn func(*model.Builder[M], string) *model.Builder[M]) *ResourceQuery[R, M] {
	if rq.customFilters == nil {
		rq.customFilters = map[string]func(*model.Builder[M], string) *model.Builder[M]{}
	}
	rq.customFilters[name] = fn
	return rq
}

// Constrain attaches query clauses (such as tenant scoping, authorization
// filters, or ordering) to an included relationship. Clauses run only when
// the client requested that include.
func (rq *ResourceQuery[R, M]) Constrain[Rel any](name string, fn func(*model.Builder[Rel]) *model.Builder[Rel]) *ResourceQuery[R, M] {
	field, ok := rq.meta.includeByName(name)
	if !ok {
		panic(fmt.Sprintf("api: %s has no api:\"includable\" field named %q", rq.meta.resType.Name(), name))
	}
	if rq.constraints == nil {
		rq.constraints = map[string]func(*model.Builder[M], int) *model.Builder[M]{}
	}
	rq.constraints[name] = func(b *model.Builder[M], limit int) *model.Builder[M] {
		return b.WithWhere(field.relation, func(q *model.Builder[Rel]) *model.Builder[Rel] {
			q = fn(q)
			if limit > 0 {
				q = q.Limit(limit)
			}
			return q
		})
	}
	return rq
}

func (rq *ResourceQuery[R, M]) project(m M) R {
	return projectAs[R](rq.meta, reflect.ValueOf(m), rq.query.includes, true)
}

func (rq *ResourceQuery[R, M]) projectSlice(rows []M) []R {
	out := make([]R, len(rows))
	for i := range rows {
		out[i] = rq.project(rows[i])
	}
	return out
}

// Get executes the query, checks per-parent include limits, and returns every
// matching record projected into R.
func (rq *ResourceQuery[R, M]) Get(ctx context.Context) ([]R, error) {
	b, err := rq.prepare()
	if err != nil {
		return nil, err
	}
	rows, err := b.Get(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkIncludeLimits(rq.meta, rq.query.includes, rows); err != nil {
		return nil, err
	}
	return rq.projectSlice(rows), nil
}

// First executes the query, checks per-parent include limits, and returns the
// first matching record projected into *R, or [*db.NotFoundError] when no row
// matches.
func (rq *ResourceQuery[R, M]) First(ctx context.Context) (*R, error) {
	b, err := rq.prepare()
	if err != nil {
		return nil, err
	}
	row, err := b.First(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkIncludeLimits(rq.meta, rq.query.includes, []M{row}); err != nil {
		return nil, err
	}
	res := rq.project(row)
	return &res, nil
}

// Paginate executes the query with full count pagination, checks per-parent
// include limits, preserves active query parameters in page links, and maps
// items into R.
func (rq *ResourceQuery[R, M]) Paginate(ctx context.Context, page pagination.Page) (*pagination.Paginator[R], error) {
	b, err := rq.prepare()
	if err != nil {
		return nil, err
	}
	p, err := b.Paginate(ctx, page)
	if err != nil {
		return nil, err
	}
	if err := checkIncludeLimits(rq.meta, rq.query.includes, p.Items()); err != nil {
		return nil, err
	}
	return p.WithQueryString().Map(rq.project), nil
}

// SimplePaginate executes the query with simple pagination, checks per-parent
// include limits, preserves active query parameters in page links, and maps
// items into R.
func (rq *ResourceQuery[R, M]) SimplePaginate(ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[R], error) {
	b, err := rq.prepare()
	if err != nil {
		return nil, err
	}
	p, err := b.SimplePaginate(ctx, page)
	if err != nil {
		return nil, err
	}
	if err := checkIncludeLimits(rq.meta, rq.query.includes, p.Items()); err != nil {
		return nil, err
	}
	return p.WithQueryString().Map(rq.project), nil
}

// CursorPaginate executes the query with cursor pagination, checks per-parent
// include limits, preserves active query parameters in page links, and maps
// items into R. When client ?sort= clauses do not include the model's primary
// key, the primary key is appended as a tie-breaker so cursor pages stay
// deterministic across rows with equal sort values.
func (rq *ResourceQuery[R, M]) CursorPaginate(ctx context.Context, page pagination.Page) (*pagination.CursorPaginator[R], error) {
	b, err := rq.prepare()
	if err != nil {
		return nil, err
	}
	if len(rq.query.sorts) > 0 {
		pk := primaryKeyColumn(rq.meta.modelInfo)
		hasPK := false
		for _, s := range rq.query.sorts {
			if field, ok := rq.meta.sorts[s.Field]; ok && field.column.Name == pk {
				hasPK = true
				break
			}
		}
		if pk != "" && !hasPK {
			b = b.OrderBy(pk)
		}
	}
	p, err := b.CursorPaginate(ctx, page)
	if err != nil {
		return nil, err
	}
	if err := checkIncludeLimits(rq.meta, rq.query.includes, p.Items()); err != nil {
		return nil, err
	}
	return p.WithQueryString().Map(rq.project), nil
}

func primaryKeyColumn(info apispec.ModelInfo) string {
	for _, c := range info.Columns {
		if c.PrimaryKey {
			return c.Name
		}
	}
	return ""
}

func (rq *ResourceQuery[R, M]) prepare() (*model.Builder[M], error) {
	b := rq.builder

	for _, name := range rq.query.filterOrder {
		val := rq.query.filters[name]
		if custom, ok := rq.customFilters[name]; ok {
			b = custom(b, val)
			continue
		}
		field, ok := rq.meta.filters[name]
		if !ok {
			allowed := slices.Clone(rq.meta.filterOrd)
			for customName := range rq.customFilters {
				if !slices.Contains(allowed, customName) {
					allowed = append(allowed, customName)
				}
			}
			slices.Sort(allowed)
			if len(allowed) == 0 {
				return nil, badRequestf("Filtering by %q is not allowed.", name)
			}
			return nil, badRequestf("Filtering by %q is not allowed. Allowed filters: %s.", name, strings.Join(allowed, ", "))
		}

		parsed, ok := apispec.ParseColumnValue(field.column.Type, val)
		if !ok {
			return nil, badRequestf("Invalid value %q for filter %q.", val, name)
		}
		b = b.WhereEq(field.column.Name, parsed)
	}

	if len(rq.query.sorts) > 0 {
		b = b.Reorder()
		for _, s := range rq.query.sorts {
			field, ok := rq.meta.sorts[s.Field]
			if !ok {
				return nil, badRequestf("Sorting by %q is not allowed.", s.Field)
			}
			if s.Desc {
				b = b.OrderByDesc(field.column.Name)
			} else {
				b = b.OrderBy(field.column.Name)
			}
		}
	}

	for _, name := range rq.query.includes {
		field, ok := rq.meta.includeByName(name)
		if !ok {
			return nil, badRequestf("Including %q is not allowed.", name)
		}
		limit := 0
		if field.limit > 0 {
			limit = field.limit + 1
		}
		if apply, has := rq.constraints[name]; has {
			b = apply(b, limit)
		} else if limit > 0 {
			b = apispec.WithRelationLimit(b, field.relation, limit).(*model.Builder[M])
		} else {
			b = b.With(field.relation)
		}
	}

	return b, nil
}

func checkIncludeLimits[M any](meta *resourceMeta, includes []string, models []M) error {
	if len(includes) == 0 || len(models) == 0 {
		return nil
	}
	for _, name := range includes {
		field, ok := meta.includeByName(name)
		if !ok || field.limit <= 0 || !field.relInfo.Many {
			continue
		}
		for i := range models {
			mv := reflect.ValueOf(models[i])
			relVal := mv.FieldByIndex(field.relInfo.Index)
			if relVal.Len() > field.limit {
				return badRequestf("Including %q exceeded the limit of %d items per record.", field.name, field.limit)
			}
		}
	}
	return nil
}

func badRequest(msg string) error {
	return &web.Error{Status: http.StatusBadRequest, Message: msg}
}

func badRequestf(format string, args ...any) error {
	return &web.Error{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}
