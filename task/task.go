// Package task runs work concurrently, with a time limit, or in a goroutine
// of its own, and keeps the application's scope in each piece of work:
//
//	users := task.Go(r, db.Table("users").Count)
//	orders := task.Go(r, db.Table("orders").Count)
//
//	userCount, err := users.Wait()
//	// ...
//	orderCount, err := orders.Wait()
//
// Each function receives a context that keeps the caller's values, such as
// the application, the request's logged-in user, and its trace, so the
// database, cache, and HTTP client work in it as they do in the caller. A
// panic in a function comes back as a [web.PanicError], which responds
// with a 500, rather than ending the process as a panic in a goroutine of
// your own does.
//
// Inside a transaction, such as in db.Transaction or in a test with
// laraveltest.RefreshDatabase, the functions still run concurrently, and
// their queries run in the transaction, taking turns on its connection.
//
// For work that nobody waits for, use web.Request.Background or
// laravel.Background, which the server waits for when it shuts down.
package task

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"
)

// Run runs the functions concurrently, waits for all of them, and returns
// the first error one of them returns:
//
//	var user models.User
//	var orders []models.Order
//	err := task.Run(r,
//		func(ctx context.Context) (err error) {
//			user, err = model.Find[models.User](ctx, id)
//			return err
//		},
//		func(ctx context.Context) (err error) {
//			orders, err = model.Query[models.Order]().Where("user_id", "=", id).Get(ctx)
//			return err
//		},
//	)
//
// Once one function fails, the context of the others ends with its error
// as the cause, so the work they have left stops early. Each function
// writes its own results, as above, and Run returns only once every
// function has returned, so the caller may read them after it.
func Run(ctx context.Context, fns ...func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for _, fn := range fns {
		wg.Go(func() {
			if _, err := result(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, fn(ctx) }); err != nil {
				once.Do(func() {
					first = err
					cancel(err)
				})
			}
		})
	}
	wg.Wait()

	return first
}

// Map calls fn for each item, with at most limit calls running at once,
// and returns their results in the order of items, such as to fetch many
// pages from an API without flooding it:
//
//	responses, err := task.Map(r, orgs, 5, func(ctx context.Context, org string) (*httpclient.Response, error) {
//		return httpclient.URLParameters("org", org).Get(ctx, "https://api.github.com/orgs/{org}")
//	})
//
// Map returns the first error a call returns, and then starts no more
// calls and ends the context of those still running. It panics when limit
// is less than 1.
func Map[T, R any](ctx context.Context, items []T, limit int, fn func(ctx context.Context, item T) (R, error)) ([]R, error) {
	if limit < 1 {
		panic(fmt.Sprintf("task.Map: the limit is %d, but it must be at least 1, such as 5", limit))
	}
	results := make([]R, len(items))
	call := func(ctx context.Context, i int) error {
		var err error
		results[i], err = result(ctx, func(ctx context.Context) (R, error) { return fn(ctx, items[i]) })

		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		wg    sync.WaitGroup
		next  atomic.Int64
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() {
			first = err
			cancel(err)
		})
	}
	for range min(limit, len(items)) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(items); i = int(next.Add(1) - 1) {
				if ctx.Err() != nil {
					fail(context.Cause(ctx))
					return
				}
				if err := call(ctx, i); err != nil {
					fail(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}

	return results, nil
}

// First runs the functions concurrently and returns the result of
// whichever finishes first, such as the faster of two services that answer
// the same question:
//
//	rates, err := task.First(r, primary.LatestRates, backup.LatestRates)
//
// The first function to return wins, even with an error. Once one wins,
// the context of the others ends, and First returns without waiting for
// them, so their functions must stop when their context ends, as queries
// and HTTP requests do. Their results are dropped.
func First[T any](ctx context.Context, fns ...func(ctx context.Context) (T, error)) (T, error) {
	if len(fns) == 0 {
		panic("task.First: pass at least one function")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	finished := make(chan outcome[T], len(fns))
	for _, fn := range fns {
		go func() {
			value, err := result(ctx, fn)
			finished <- outcome[T]{value, err}
		}()
	}
	won := <-finished

	return won.value, won.err
}

// Timeout runs fn with a context that ends after limit, and returns fn's
// result, or a [*TimeoutError] when the limit passes first:
//
//	res, err := task.Timeout(r, 3*time.Second, func(ctx context.Context) (*httpclient.Response, error) {
//		return httpclient.Get(ctx, "https://rates.example.com/latest")
//	})
//	if _, ok := errors.AsType[*task.TimeoutError](err); ok {
//		// Fall back to the rates from the cache...
//	}
//
// A handler that fails with the error responds with a 504 Gateway Timeout.
// Timeout returns when the limit passes, without waiting for fn, whose
// context has ended by then, so fn's result is dropped.
func Timeout[T any](ctx context.Context, limit time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	timedOut := &TimeoutError{Limit: limit}
	limited, cancel := context.WithTimeoutCause(ctx, limit, timedOut)
	defer cancel()

	finished := make(chan outcome[T], 1)
	go func() {
		value, err := result(limited, fn)
		finished <- outcome[T]{value, err}
	}()

	select {
	case done := <-finished:
		return done.value, timeoutOf(limited, done.err)
	case <-limited.Done():
		var zero T

		return zero, context.Cause(limited)
	}
}

// timeoutOf returns err, or the context's cause when err is the context
// ending, so fn returning ctx.Err() at the limit reads as a timeout.
func timeoutOf(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil && err == ctx.Err() {
		return context.Cause(ctx)
	}

	return err
}

// A TimeoutError is the error of work that didn't finish within the limit
// that [Timeout] gave it. It responds with a 504 Gateway Timeout, and it
// matches context.DeadlineExceeded with errors.Is.
type TimeoutError struct {
	// Limit is the time the work had.
	Limit time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("task: the work didn't finish within %s", e.Limit)
}

// Unwrap returns context.DeadlineExceeded.
func (e *TimeoutError) Unwrap() error {
	return context.DeadlineExceeded
}

// Timeout reports true, as net.Error's Timeout does.
func (e *TimeoutError) Timeout() bool {
	return true
}

// StatusCode returns 504.
func (e *TimeoutError) StatusCode() int {
	return http.StatusGatewayTimeout
}

// Sleep pauses for d, such as between calls to a rate-limited API, and
// returns nil. When ctx ends first, Sleep returns at once with the cause,
// such as the request ending because the visitor left:
//
//	if err := task.Sleep(ctx, 500*time.Millisecond); err != nil {
//		return err
//	}
func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// A Task is a function that [Go] started, whose result [Task.Wait]
// returns.
type Task[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// Go starts fn in a goroutine of its own and returns at once, so the
// caller can do other work and collect fn's result later with
// [Task.Wait]:
//
//	orders := task.Go(r, db.Table("orders").Count)
//
//	users, err := db.Table("users").Count(r)
//	if err != nil {
//		return web.Fail(err)
//	}
//	count, err := orders.Wait()
//
// fn's context keeps ctx's values and cancellation, so fn stops when the
// request ends. Nothing reports fn's error, so return it from Wait. A
// task that nobody waits for keeps running, but the server doesn't wait
// for it when it shuts down: for that, use web.Request.Background.
func Go[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) *Task[T] {
	t := &Task[T]{done: make(chan struct{})}
	go func() {
		defer close(t.done)
		t.value, t.err = result(ctx, fn)
	}()

	return t
}

// Wait waits for the task's function to return, and returns its result. A
// panic in the function is a [web.PanicError]. Wait may be called more
// than once, and from several goroutines.
func (t *Task[T]) Wait() (T, error) {
	<-t.done

	return t.value, t.err
}

type outcome[T any] struct {
	value T
	err   error
}

// result runs fn as work of its own in ctx's transaction, if it has one,
// and returns a panic in it as a [web.PanicError].
func result[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) (value T, err error) {
	defer func() {
		if panicked := recover(); panicked != nil {
			err = &web.PanicError{Value: panicked, Stack: debug.Stack()}
		}
	}()

	return fn(db.Concurrent(ctx))
}
