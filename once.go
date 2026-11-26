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

// Once wraps fn so it runs at most once per unit of work (each HTTP request,
// job attempt, command, scheduled task, or test client.Context). Subsequent
// calls in the same unit of work return the cached value and error, and
// concurrent calls wait for the first execution to finish so middleware and
// handlers can share one query:
//
//	var UserCount = laravel.Once(func(ctx context.Context) (int64, error) {
//		return model.Query[models.User]().Count(ctx)
//	})
//
// Background work started from a request shares that request's memoized
// values. Results from panics or canceled contexts are not cached. The
// returned function panics when ctx does not carry an application scope, or
// when fn re-enters itself (directly or through a mutual dependency), which
// would otherwise deadlock.
func Once[T any](fn func(ctx context.Context) (T, error)) func(ctx context.Context) (T, error) {
	id := new(onceID)

	return func(ctx context.Context) (T, error) {
		value, err := scope.Once(ctx, "laravel.Once", id, func(ctx context.Context) (any, error) { return fn(ctx) })
		v, _ := value.(T)

		return v, err
	}
}

// OnceFor wraps fn so it runs at most once per key in each unit of work,
// memoizing each key independently with the same lifecycle and panic rules as
// [Once]:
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
