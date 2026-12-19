package laravel

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
)

// OnFinish registers fn to run when ctx's unit of work finishes (an HTTP
// request, console command, queued job, scheduled task, tick, background task,
// or test client.Context):
//
//	laravel.OnFinish(ctx, func(ctx context.Context) error {
//		return os.RemoveAll(workingDir)
//	})
//
// Callbacks run in registration order even when the unit of work fails or
// panics. For HTTP requests, callbacks run before the response is sent (and
// callbacks registered inside a streamed response producer run once the stream
// finishes). When a route times out, they wait for its handler to return
// rather than run alongside it, and then start as background work that keeps
// the request's values but not its cancellation. Nothing waits for such a
// handler, not even shutdown, so one that never returns never runs them (see
// [web.Handler.Within]). To run quick cleanup after an HTTP response has
// already been flushed, use [web.Request.AfterResponse]; to run slow work
// without delaying the response, call [Background] or [web.Request.Background].
//
// Each callback receives a context that carries the values present when
// OnFinish was called (such as log values and the authenticated user) outside
// any inner database transaction, while keeping the unit of work's live
// cancellation and deadline. If fn returns an error or panics, Laravel reports
// it and continues running the remaining callbacks without changing the HTTP
// response or command exit code.
//
// OnFinish panics if fn is nil, if ctx does not carry an application scope, if
// ctx was created with [App.Context] outside a framework entry point, or if
// the unit of work has already finished.
func OnFinish(ctx context.Context, fn func(ctx context.Context) error) {
	scope.OnFinish(ctx, "laravel.OnFinish", finishValues(ctx), fn)
}

// OnFinishFor registers fn under key to run when ctx's unit of work finishes,
// keeping at most one pending callback per key:
//
//	laravel.OnFinishFor(ctx, "bulk-ops", func(ctx context.Context) error {
//		return flushPending(ctx)
//	})
//
// Calling OnFinishFor again with a key that already has a pending callback
// replaces the earlier callback in place, preserving its position in the
// execution order. Re-registering key once its callback has started running
// schedules another run before the unit of work closes. Packages may use an
// unexported struct type as key to avoid collisions with other callers.
//
// OnFinishFor follows the same execution, error-reporting, and panic rules as
// [OnFinish].
func OnFinishFor[K comparable](ctx context.Context, key K, fn func(ctx context.Context) error) {
	scope.OnFinishFor(ctx, "laravel.OnFinishFor", key, finishValues(ctx), fn)
}

func finishValues(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}

	return context.WithoutCancel(db.Outside(ctx))
}
