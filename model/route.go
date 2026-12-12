package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
	"go.laravel.com/str"
)

// Request is the subset of an HTTP request needed by [FromRoute] and
// [FromRouteBy]: a context carrying the application scope and a PathValue
// lookup for route parameters. *web.Request implements Request.
type Request interface {
	context.Context
	PathValue(name string) string
}

// FromRoute resolves the model of type T identified by the route parameter
// using the route's binding field or the model's route key. The parameter
// defaults to the snake-case model name, such as blog_post for BlogPost:
//
//	post, err := model.FromRoute[models.Post](r)
//	if err != nil {
//		return web.Fail(err)
//	}
//
// For a different parameter name, such as /articles/{article}, pass it
// explicitly: model.FromRoute[models.Post](r, "article").
//
// The route key defaults to ID unless T defines a RouteKeyName() string
// method. The parameter string is parsed into the key field's type; if parsing
// fails or no row matches, FromRoute returns [*db.NotFoundError], which maps
// to HTTP 404.
func FromRoute[T any](r Request, param ...string) (T, error) {
	return Query[T]().FromRoute(r, param...)
}

// FromRouteBy resolves the model of type T whose column matches the route
// parameter param, parsing the parameter into that column's field type:
//
//	post, err := model.FromRouteBy[models.Post](r, "post", "slug")
//
// If parsing fails or no row matches, FromRouteBy returns [*db.NotFoundError].
func FromRouteBy[T any](r Request, param, column string) (T, error) {
	return Query[T]().FromRouteBy(r, param, column)
}

// FromRoute applies the builder's clauses to [FromRoute]. It uses the route's
// explicit binding column (such as {post:slug}) or the model's route key.
// Scoping through a relationship returns 404 for another parent's child:
//
//	post, err := model.Related[models.Post](&user, "posts").FromRoute(r)
//
// For /users/{user}/articles/{article}, use FromRoute(r, "article").
func (b *Builder[T]) FromRoute(r Request, params ...string) (T, error) {
	var param string
	switch len(params) {
	case 0:
		param = b.schema.routeParameter()
	case 1:
		param = params[0]
	default:
		panic("model.FromRoute accepts at most one route parameter; pass the name that identifies the model")
	}

	if fielded, ok := r.(interface{ RouteField(string) string }); ok {
		if column := fielded.RouteField(param); column != "" {
			return b.FromRouteBy(r, param, column)
		}
	}

	return b.findBy(r, b.schema.routeKey(), r.PathValue(param))
}

// FromRouteBy resolves the model matching both the builder's clauses and the
// route parameter param on column, returning [*db.NotFoundError] if parsing
// fails or no row matches.
func (b *Builder[T]) FromRouteBy(r Request, param, column string) (T, error) {
	return b.findBy(r, b.schema.field(column), r.PathValue(param))
}

// RouteParameter returns the parameter name [FromRoute] infers for a model,
// such as blog_post for BlogPost. It returns an empty string for non-models.
func RouteParameter(value any) string {
	s := routeSchema(reflect.Indirect(reflect.ValueOf(value)))
	if s == nil {
		return ""
	}

	return s.routeParameter()
}

func (s *schema) routeParameter() string {
	return str.Snake(s.name)
}

// RouteKey returns the route parameter value for value: the specified column
// when column is non-empty, or the model's route key (ID unless RouteKeyName
// overrides it). Non-model values are returned unchanged, and join-row wrapper
// structs resolve through their embedded model. RouteKey returns an error if
// column does not exist on the model.
func RouteKey(value any, column string) (any, error) {
	v := reflect.Indirect(reflect.ValueOf(value))
	s := routeSchema(v)
	if s == nil {
		return value, nil
	}

	f := s.routeKey()
	if column != "" {
		var ok bool
		if f, ok = s.lookup(column); !ok {
			return nil, fmt.Errorf("model: %s has no %s column", v.Type(), column)
		}
	}
	// The copy lets Value allocate a nil embedded pointer without changing
	// the caller's model.
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)

	return f.Value(copied).Interface(), nil
}

func routeSchema(v reflect.Value) *schema {
	if v.Kind() != reflect.Struct {
		return nil
	}
	if _, ok := v.Type().FieldByName("ID"); !ok {
		return nil
	}

	return schemaFor(v.Type())
}

// findBy returns the model whose field holds text, parsed to the field's
// type.
func (b *Builder[T]) findBy(ctx context.Context, f field, text string) (T, error) {
	key, ok := parse(f.typ, text)
	if !ok {
		var zero T
		return zero, &db.NotFoundError{Table: b.schema.table}
	}

	return b.Where(f.Column, "=", key).First(ctx)
}

// routeKey returns the field that a route parameter finds the model by.
func (s *schema) routeKey() field {
	if s.routeColumn == "" {
		return s.key
	}

	return s.field(s.routeColumn)
}

// routeColumn reads the column that t's RouteKeyName method names, or "".
func routeColumn(t reflect.Type, s *schema) string {
	named, ok := reflect.New(t).Interface().(interface{ RouteKeyName() string })
	if !ok {
		return ""
	}
	column := named.RouteKeyName()
	if _, ok := s.lookup(column); !ok {
		panic(fmt.Sprintf("model: %s's RouteKeyName names %q, which isn't one of its columns", s.name, column))
	}

	return column
}
