package model

import (
	"context"
	"reflect"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/internal/apispec"
)

func init() {
	apispec.ModelInfoOf = modelInfoOf
	apispec.ParseColumnValue = parseColumnValue
	apispec.WithRelationLimit = withRelationLimit
	apispec.LoadRelationLimit = loadRelationLimit
	apispec.LoadRelationWhere = loadRelationWhere
}

type loadBuilder interface {
	scopeBuilder
	getLoading() loading
}

func (b *Builder[T]) getLoading() loading {
	return b.loading
}

type limitLoadable interface {
	withRelationLimit(relation string, limit int) any
}

func (b *Builder[T]) withRelationLimit(relation string, limit int) any {
	b.schema.path(relation)
	return b.withLoading(loading{
		loads: []load{{
			path: relation,
			query: func(q *db.Query) (*db.Query, loading) {
				return q.Limit(limit), loading{}
			},
		}},
	})
}

func withRelationLimit(builder any, relation string, limit int) any {
	return builder.(limitLoadable).withRelationLimit(relation, limit)
}

func loadRelationLimit(ctx context.Context, modelPtr any, relation string, limit int) error {
	rv := reflect.ValueOf(modelPtr)
	s := schemaFor(rv.Elem().Type())
	s.path(relation)
	l := loading{
		loads: []load{{
			path: relation,
			query: func(q *db.Query) (*db.Query, loading) {
				return q.Limit(limit), loading{}
			},
		}},
	}
	return s.load(ctx, []reflect.Value{rv.Elem()}, l)
}

func loadRelationWhere(ctx context.Context, modelPtr any, relation string, builderType reflect.Type, apply func(builder any) any, limit int) error {
	rv := reflect.ValueOf(modelPtr)
	s := schemaFor(rv.Elem().Type())
	_, last := s.path(relation)
	relType := builderType.Elem()
	b := reflect.New(relType).Interface().(loadBuilder)
	gotModel := b.start(db.Table(schemaFor(last.related).table))
	if gotModel != schemaFor(last.related).model {
		panic("model: " + s.name + "'s " + relation + " holds " + last.related.String() + ", not " + gotModel.String())
	}
	l := loading{
		loads: []load{{
			path: relation,
			of:   gotModel,
			query: func(q *db.Query) (*db.Query, loading) {
				var nested loading
				q = q.Scope(func(q *db.Query) *db.Query {
					lb := reflect.New(relType).Interface().(loadBuilder)
					lb.start(q)
					out := apply(lb).(loadBuilder)
					nested = out.getLoading()
					built := out.built()
					if limit > 0 {
						built = built.Limit(limit)
					}
					return built
				})
				return q, nested
			},
		}},
	}
	return s.load(ctx, []reflect.Value{rv.Elem()}, l)
}

func modelInfoOf(t reflect.Type) (apispec.ModelInfo, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return apispec.ModelInfo{}, false
	}
	if _, ok := t.FieldByName("ID"); !ok {
		return apispec.ModelInfo{}, false
	}
	s := schemaFor(t)
	info := apispec.ModelInfo{
		Name:           s.name,
		Table:          s.table,
		RouteParameter: s.routeParameter(),
		RouteKeyColumn: s.routeKey().Column,
		Columns:        make([]apispec.ColumnInfo, len(s.fields)),
		Relations:      make([]apispec.RelationInfo, len(s.relations)),
	}
	for i, f := range s.fields {
		info.Columns[i] = apispec.ColumnInfo{
			Name:       f.Column,
			FieldName:  t.FieldByIndex(f.Index).Name,
			Index:      f.Index,
			Type:       f.typ,
			PrimaryKey: f.Column == s.key.Column,
		}
	}
	for i, r := range s.relations {
		info.Relations[i] = apispec.RelationInfo{
			Name:        r.name,
			FieldName:   r.fieldName,
			Kind:        string(r.kind),
			Index:       r.index,
			Type:        r.typ,
			RelatedType: r.related,
			Many:        r.typ.Kind() == reflect.Slice,
			MorphTo:     r.kind == morphTo,
		}
	}

	return info, true
}

func parseColumnValue(t reflect.Type, text string) (any, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool:
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		default:
			return nil, false
		}
	case reflect.Float32:
		n, err := strconv.ParseFloat(text, 32)
		return float32(n), err == nil
	case reflect.Float64:
		n, err := strconv.ParseFloat(text, 64)
		return n, err == nil
	}

	return parse(t, text)
}
