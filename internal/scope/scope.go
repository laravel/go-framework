// Package scope carries the application in a context, from the entry points
// that start work, such as the kernel for a request and the command runner,
// to the packages that read it, such as config. Each reading package asserts
// the application to a small interface of its own, so this package imports
// none of them.
package scope

import (
	"context"
	"log/slog"
)

type key struct{}

type scopeContext struct {
	context.Context
	app  any
	unit unit
}

func (c *scopeContext) Value(k any) any {
	switch k {
	case key{}:
		return c.app
	case unitKey{}:
		return &c.unit
	case finishKey{}:
		return (*finishContext)(nil)
	default:
		return c.Context.Value(k)
	}
}

// With returns a copy of ctx that carries app, and starts a unit of work,
// whose values [Once] remembers. The returned context has no finish lifecycle
// until an entry point attaches one with [WithFinish] or [WithFinisher].
func With(ctx context.Context, app any) context.Context {
	return &scopeContext{Context: ctx, app: app}
}

// Get returns the application that ctx carries, as T, the interface of what
// the caller reads. It panics when ctx carries none, naming function, the
// exported function that needed it.
func Get[T any](ctx context.Context, function string) T {
	app, ok := ctx.Value(key{}).(T)
	if !ok {
		missing(function)
	}

	return app
}

func missing(function string) {
	panic(function + " needs the application's context, but ctx doesn't carry it: pass the request, the ctx that your job, listener, or command received, or client.Context() in a test, not context.Background() or t.Context()")
}

// Find returns the application that ctx carries, as T, and whether it
// carries one, for framework code that works without an application too.
func Find[T any](ctx context.Context) (T, bool) {
	app, ok := ctx.Value(key{}).(T)

	return app, ok
}

// Logger returns the logger of the application that ctx carries, or
// slog.Default when ctx carries none, for framework code that works
// without an application too.
func Logger(ctx context.Context) *slog.Logger {
	if app, ok := Find[interface{ Logger() *slog.Logger }](ctx); ok {
		return app.Logger()
	}

	return slog.Default()
}
