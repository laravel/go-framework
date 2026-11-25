// Package web holds the types every part of the HTTP layer shares: the
// request, the response, handlers, middleware, and errors.
//
// A handler takes a request and returns a response. [Fail] turns an error
// into its response:
//
//	func Show(r *web.Request) *web.Response {
//		user, err := find(r, r.PathValue("user"))
//		if err != nil {
//			return web.Fail(err)
//		}
//
//		return web.JSON(user)
//	}
//
// A [Request] embeds the standard *http.Request, so its headers and URL are
// the ones every Go library expects. A Request is also the request's
// context.Context, so a handler passes r to the code it calls, as Show passes
// it to find. A [Response] is a value until the kernel writes it, so
// middleware can change its status, headers, and cookies after the handler
// returns.
package web

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.laravel.com/internal/symbol"
)

// A Handler responds to a request. To respond with an error, return
// [Fail]: see [Error] for how the status is chosen.
type Handler func(r *Request) *Response

// Next calls the rest of the middleware and the handler. It returns a
// response even when the handler fails, because the error has been turned
// into its response by then.
type Next func(r *Request) *Response

// Middleware runs around a handler. It can respond without calling next,
// change the request it passes on, and change the response that comes back.
type Middleware interface {
	Handle(r *Request, next Next) *Response
}

// MiddlewareFunc makes a function a [Middleware].
type MiddlewareFunc func(r *Request, next Next) *Response

func (f MiddlewareFunc) Handle(r *Request, next Next) *Response {
	return f(r, next)
}

// Through returns h wrapped in the given middleware. The first runs
// outermost.
func (h Handler) Through(middleware ...Middleware) Handler {
	for _, m := range slices.Backward(middleware) {
		inner := h
		h = func(r *Request) *Response {
			return m.Handle(r, inner.Respond)
		}
	}

	return h
}

// Respond runs h and returns its finished response. A [Fail] response or a
// panic becomes the error's response, and is reported when it is a server
// error. A nil response is a 204.
func (h Handler) Respond(r *Request) (res *Response) {
	defer func() {
		if value := recover(); value != nil {
			res = r.state.kernel.renderError(r, recovered(value), nil)
		}
	}()

	res = h(r)
	if res == nil {
		res = NoContent()
	}
	if err := res.finish(r); err != nil {
		rendered := r.state.kernel.renderError(r, err, res.callers)
		if res.err != nil {
			// The headers and cookies chained onto a Fail response, such
			// as a Retry-After, belong on the error's response.
			maps.Copy(rendered.Header, res.Header)
			for _, cookie := range res.cookies {
				rendered.WithCookie(cookie)
			}
		}

		return rendered
	}

	return res
}

// Within returns h, answering with a 503 for cause when h takes longer than
// timeout, or is still running at the server's shutdown deadline. The
// request's context is canceled with cause at the deadline. The router runs
// each route this way.
//
// h runs on its own copy of the request's state, which becomes the
// request's when h answers. A handler that outlives the deadline keeps its
// copy, so it can't change the session, input, or cookies of the request
// that answers with the 503.
func (h Handler) Within(timeout time.Duration, cause error) Handler {
	return func(r *Request) *Response {
		// The context stays live after an answer in time, since a streamed
		// body is sent after the handler returns.
		ctx, cancel := context.WithCancelCause(r.Context())
		timer := time.AfterFunc(timeout, func() { cancel(cause) })
		defer timer.Stop()

		detached := *r.state
		run := &Request{Request: r.Request.WithContext(ctx), state: &detached}
		answered := make(chan *Response, 1)
		go func() { answered <- h.Respond(run) }()

		var res *Response
		select {
		case res = <-answered:
		case <-ctx.Done():
			if stopped := context.Cause(ctx); stopped == cause || stopped == ErrShutdown {
				return Fail(&Error{Status: http.StatusServiceUnavailable, Err: stopped})
			}

			// The visitor left, and the handler's answer is still the one
			// to log.
			res = <-answered
		}
		*r.state = detached

		return res
	}
}

// A Stack is an ordered list of middleware.
type Stack []Middleware

// Append adds middleware to the end of the stack, closest to the handler.
func (s *Stack) Append(middleware ...Middleware) {
	*s = append(*s, middleware...)
}

// Prepend adds middleware to the start of the stack, furthest from the
// handler.
func (s *Stack) Prepend(middleware ...Middleware) {
	*s = append(slices.Clone(middleware), *s...)
}

// Remove takes every middleware of the same type as one of the given out of
// the stack. The values' fields don't matter, so middleware.TrimStrings{}
// removes a TrimStrings with any settings.
func (s *Stack) Remove(middleware ...Middleware) {
	*s = slices.DeleteFunc(*s, func(m Middleware) bool {
		return slices.ContainsFunc(middleware, func(other Middleware) bool { return sameType(m, other) })
	})
}

// Replace swaps the middleware of the same type as m for m, keeping its
// place. It reports whether the stack had one.
func (s *Stack) Replace(m Middleware) bool {
	replaced := false
	for i, current := range *s {
		if sameType(current, m) {
			(*s)[i] = m
			replaced = true
		}
	}

	return replaced
}

// Names returns the full names of the stack's middleware in the order they
// run, such as go.laravel.com/middleware.ValidateCSRFToken: each one's
// type, or the function it was made from with [MiddlewareFunc] or
// [WrapMiddleware].
func (s Stack) Names() []string {
	var names []string
	for _, m := range s {
		names = append(names, name(m))
	}

	return names
}

func name(m Middleware) string {
	switch m := m.(type) {
	case MiddlewareFunc:
		return funcName(m)
	case wrapped:
		return funcName(m.standard)
	}

	t := indirect(reflect.TypeOf(m))
	if t == nil || t.Name() == "" {
		return fmt.Sprint(t)
	}

	return t.PkgPath() + "." + t.Name()
}

// funcName returns a function's name, such as app/routes.noIndex. A method
// value, such as headers.Handler, is named for its method.
func funcName(f any) string {
	return strings.TrimSuffix(symbol.Unescape(runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()), "-fm")
}

// sameType reports whether two middleware are the same kind: of the same
// type, or made from the same function with [MiddlewareFunc] or
// [WrapMiddleware].
func sameType(a, b Middleware) bool {
	return identity(a) == identity(b)
}

// code is a function's code, which is all that tells functions apart. A
// function literal has one between all its values, as a type does.
type code uintptr

func identity(m Middleware) any {
	switch m := m.(type) {
	case MiddlewareFunc:
		return code(reflect.ValueOf(m).Pointer())
	case wrapped:
		return code(reflect.ValueOf(m.standard).Pointer())
	}

	return indirect(reflect.TypeOf(m))
}

func indirect(t reflect.Type) reflect.Type {
	if t != nil && t.Kind() == reflect.Pointer {
		return t.Elem()
	}

	return t
}
