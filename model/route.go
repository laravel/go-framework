package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// Request is the subset of an HTTP request needed by [FromRoute] and
// [FromRouteBy]: a context carrying the application scope and a PathValue
// lookup for route parameters. *web.Request implements Request.
//
// A request may also have the methods RouteField(param string) string and
// RouteScope(param string) (relation, parent string), which report the route's
// binding columns and parent scopes. *web.Request has them, and so does a type
// that embeds it. A wrapper that holds a request in a named field must
// forward both methods: without RouteScope, the guards of a scoped parameter
// can't see that the route scopes it, and [FromRoute] finds the model of any
// parent.
type Request interface {
	context.Context
	PathValue(name string) string
}

// FromRoute resolves the model of type T identified by the route parameter
// param using the route's binding field or the model's route key:
//
//	post, err := model.FromRoute[models.Post](r, "post")
//	if err != nil {
//		return web.Fail(err)
//	}
//
// The route key defaults to ID unless T defines a RouteKeyName() string
// method. The parameter string is parsed into the key field's type; if parsing
// fails or no row matches, FromRoute returns [*db.NotFoundError], which maps
// to HTTP 404. FromRoute panics if the route scopes param to a parent (with
// ScopeBinding or ScopeBindings), because a lookup by the route key alone finds
// the model of any parent; use [FromRouteIn] instead.
func FromRoute[T any](r Request, param string) (T, error) {
	return Query[T]().FromRoute(r, param)
}

// FromRouteBy resolves the model of type T whose column matches the route
// parameter param, parsing the parameter into that column's field type:
//
//	post, err := model.FromRouteBy[models.Post](r, "post", "slug")
//
// If parsing fails or no row matches, FromRouteBy returns [*db.NotFoundError].
// Like [FromRoute], it panics if the route scopes param to a parent.
func FromRouteBy[T any](r Request, param, column string) (T, error) {
	return Query[T]().FromRouteBy(r, param, column)
}

// FromRoute resolves the model matching both the builder's clauses and the
// route parameter param, using the route's explicit binding column (such as
// {post:slug}) or the model's route key. Scoping through a query or
// relationship ensures a nested route returns 404 for another parent's child:
//
//	post, err := model.Related[models.Post](&user, "posts").FromRoute(r, "post")
//
// FromRoute panics if the route scopes param to a parent (with ScopeBinding or
// ScopeBindings) and the builder doesn't come from [Related], because other
// builders may not stay inside the parent. Use [FromRouteIn] for such a route.
// A builder from [Related] starts inside the parent, but an OrWhere,
// OrWhereRaw or Union that you add to it can reach rows of other parents, as
// for any query on a relationship: wrap such conditions in [Builder.WhereGroup].
func (b *Builder[T]) FromRoute(r Request, param string) (T, error) {
	if !b.related {
		refuseScoped(r, param)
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
// fails or no row matches. Like [Builder.FromRoute], it panics for a scoped
// parameter unless the builder comes from [Related].
func (b *Builder[T]) FromRouteBy(r Request, param, column string) (T, error) {
	if !b.related {
		refuseScoped(r, param)
	}
	return b.findBy(r, b.schema.field(column), r.PathValue(param))
}

// FromRouteIn resolves the model of type R that the route parameter param
// identifies among the children of parent, through the relationship the route
// names with ScopeBinding or ScopeBindings. It returns [*db.NotFoundError],
// which maps to HTTP 404, for a model that belongs to another parent, and
// when parent is not the model that the route's parent parameter names:
//
//	route.Prefix("/teams/{team}").ScopeBindings().Resource("rooms", routing.Resource{Show: rooms.Show})
//
//	team, err := model.FromRoute[models.Team](r, "team")
//	if err != nil {
//		return web.Fail(err)
//	}
//
//	room, err := model.FromRouteIn[models.Room](r, &team, "room")
//
// FromRouteIn panics if the route doesn't scope param, because it can't tell
// which relationship to use; write [Related] and [Builder.FromRoute] for a
// route that names none. It also panics if the relationship doesn't exist or
// doesn't hold type R, as [Related] does: a route can't look that up, so the
// panic comes on the first request that reaches the handler.
func FromRouteIn[R, P any](r Request, parent *P, param string) (R, error) {
	relation, parentParam := routeScope(r, param)
	if relation == "" {
		panic(fmt.Sprintf("model: the route doesn't scope the parameter %q to a parent: call ScopeBinding(%[1]q, relation) or ScopeBindings() on its router, or find the model with model.Related[%s](parent, relation).FromRoute", param, reflect.TypeFor[R]()))
	}
	if parentParam != "" && !isRouteParent(r, parent, parentParam) {
		var zero R

		return zero, &db.NotFoundError{Table: schemaOf[R]().table}
	}

	return Related[R](parent, relation).FromRoute(r, param)
}

// isRouteParent reports whether parent is the model that the route parameter
// param names: its route key, or the column the route names for param, holds
// the parameter's value.
func isRouteParent[P any](r Request, parent *P, param string) bool {
	s := schemaOf[P]()
	f := s.routeKey()
	if fielded, ok := r.(interface{ RouteField(string) string }); ok {
		if column := fielded.RouteField(param); column != "" {
			f = s.field(column)
		}
	}

	want, ok := parse(f.typ, r.PathValue(param))
	if !ok {
		return false
	}
	// The copy lets Value allocate a nil embedded pointer without changing
	// the caller's model.
	copied := reflect.New(reflect.TypeFor[P]()).Elem()
	copied.Set(reflect.ValueOf(parent).Elem())

	return text(want) == text(f.Value(copied).Interface())
}

// text returns the text of a key, following pointers.
func text(key any) string {
	v := reflect.ValueOf(key)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}

	return fmt.Sprint(v.Interface())
}

// routeScope returns the relationship that scopes the route parameter param
// to its parent and the parameter that holds the parent, or "" if the route
// doesn't scope it or r can't say.
func routeScope(r Request, param string) (relation, parent string) {
	if scoped, ok := r.(interface {
		RouteScope(string) (string, string)
	}); ok {
		return scoped.RouteScope(param)
	}

	return "", ""
}

// refuseScoped panics if the route scopes param to a parent, where a lookup
// by the parameter alone would find the model of any parent.
func refuseScoped(r Request, param string) {
	if relation, _ := routeScope(r, param); relation != "" {
		panic(fmt.Sprintf("model: the route scopes the parameter %q to its parent through %q, so find it with model.FromRouteIn(r, &parent, %[1]q) or model.Related(&parent, %[2]q).FromRoute(r, %[1]q), and not through the parameter alone", param, relation))
	}
}

// RouteKey returns the route parameter value for value: the specified column
// when column is non-empty, or the model's route key (ID unless RouteKeyName
// overrides it). Non-model values are returned unchanged, and join-row wrapper
// structs resolve through their embedded model. RouteKey returns an error if
// column does not exist on the model.
func RouteKey(value any, column string) (any, error) {
	v := reflect.Indirect(reflect.ValueOf(value))
	if v.Kind() != reflect.Struct {
		return value, nil
	}
	if _, ok := v.Type().FieldByName("ID"); !ok {
		return value, nil
	}
	s := schemaFor(v.Type())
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
