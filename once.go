package laravel

import (
	"context"

	"go.laravel.com/internal/scope"
)

// onceID names one function that Once or OnceFor returns. It isn't empty,
// so each new one has an address of its own.
type onceID struct{ _ byte }

// onceKey names a value of a function that OnceFor returns.
type onceKey[K comparable] struct {
	id  *onceID
	key K
}

// Once returns a function that calls fn once per unit of work: once per
// request, job attempt, command, scheduled task, or client.Context()
// in a test. Later calls in the same unit of work get the first call's value and
// error, and calls at the same time wait for the first, so a handler and
// the middleware before it may both ask for a value that one query loads:
//
//	var UserCount = laravel.Once(func(ctx context.Context) (int64, error) {
//		return model.Query[models.User]().Count(ctx)
//	})
//
// Background work that a request starts shares the request's values. A call
// that panics, or that fails because its ctx ended, isn't remembered. The
// returned function panics when ctx doesn't carry the application, and
// when fn needs its own value, such as by calling the returned function
// with the ctx it received, or through another value that a goroutine is
// computing at the same time, since it would wait for itself forever.
func Once[T any](fn func(ctx context.Context) (T, error)) func(ctx context.Context) (T, error) {
	id := new(onceID)

	return func(ctx context.Context) (T, error) {
		value, err := scope.Once(ctx, "laravel.Once", id, func(ctx context.Context) (any, error) { return fn(ctx) })
		v, _ := value.(T)

		return v, err
	}
}

// OnceFor returns a function that calls fn once per key in each unit of
// work, as [Once] does, so each key's value is remembered on its own:
//
//	var FindUser = laravel.OnceFor(func(ctx context.Context, id int64) (*models.User, error) {
//		return model.Find[models.User](ctx, id)
//	})
func OnceFor[K comparable, T any](fn func(ctx context.Context, key K) (T, error)) func(ctx context.Context, key K) (T, error) {
	id := new(onceID)

	return func(ctx context.Context, key K) (T, error) {
		value, err := scope.Once(ctx, "laravel.OnceFor", onceKey[K]{id, key}, func(ctx context.Context) (any, error) { return fn(ctx, key) })
		v, _ := value.(T)

		return v, err
	}
}
