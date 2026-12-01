// Package viewrequest carries the request a view renders for, from package
// web, which renders views, to package view, whose helpers read it.
package viewrequest

import (
	"context"

	"go.laravel.com/validation"
)

type key struct{}

// With returns ctx carrying the request, a *web.Request.
func With(ctx context.Context, request any) context.Context {
	return context.WithValue(ctx, key{}, request)
}

// From returns the request ctx carries, or nil.
func From(ctx context.Context) any {
	return ctx.Value(key{})
}

type errorsKey struct{}

// inPlace are a form's errors that a view shows in place of the ones the
// session flashed.
type inPlace struct {
	bag    string
	fields validation.Errors
}

// WithErrors returns ctx carrying a form's errors, from its bag, for the
// view to show in place of the session's.
func WithErrors(ctx context.Context, bag string, fields validation.Errors) context.Context {
	return context.WithValue(ctx, errorsKey{}, inPlace{bag, fields})
}

// Errors returns the errors ctx carries for the bag, and reports whether
// it carries the bag's errors.
func Errors(ctx context.Context, bag string) (validation.Errors, bool) {
	errors, ok := ctx.Value(errorsKey{}).(inPlace)
	if !ok || errors.bag != bag {
		return nil, false
	}

	return errors.fields, true
}

// A Scope stands for the context of whichever render holds a pooled
// template, so the framework's view helpers are bound to it once instead of
// for every render. The helpers read the render's context from it each time
// they're called, through [Current], and pass that context on, never the
// Scope, since work they start, such as a query's cancellation watcher, may
// outlive the render.
type Scope struct {
	context.Context
}

// Set points the scope at ctx, the context of the render that holds it.
func (s *Scope) Set(ctx context.Context) {
	s.Context = ctx
}

// Current returns a function that returns the context that ctx stands for
// when it's called: the context of the render that holds ctx when ctx is a
// *Scope, and ctx itself otherwise.
func Current(ctx context.Context) func() context.Context {
	if s, ok := ctx.(*Scope); ok {
		return func() context.Context { return s.Context }
	}

	return func() context.Context { return ctx }
}
