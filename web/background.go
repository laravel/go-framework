package web

import (
	"context"
	"errors"
	"net/http"

	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/db"
	"go.laravel.com/internal/callsite"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
)

// Background runs work in a separate goroutine so the HTTP response does not
// wait for it, such as notifying a webhook that an order shipped:
//
//	r.Background(func(ctx context.Context) error {
//		return webhooks.OrderShipped(ctx, order.ID)
//	})
//
// Inside a database transaction, work starts after the outermost transaction
// commits, and a rollback discards it. The context passed to work keeps the
// request's values (such as the request ID for logging) but drops its
// cancellation and database transaction so work continues after the response
// completes. Read any needed request input or uploads before calling
// Background, because the request body and temporary upload files are cleaned
// up once the handler returns.
//
// Errors returned by work and recovered panics are passed to [Request.Report].
// During graceful shutdown, the server waits for background work up to
// SERVER_SHUTDOWN_TIMEOUT before canceling its context with [ErrShutdown].
// Because background work is not persisted or retried on process crash, use a
// queued job for work that must not be lost.
func (r *Request) Background(work func(ctx context.Context) error) {
	snapshot := *r.state
	req := &Request{Request: r.Request.WithContext(r.Context()), state: &snapshot}
	r.state.kernel.background(r.Context(), work, func(ctx context.Context, err error) {
		req.WithContext(ctx).Report(err)
	})
}

// finishAbandoned returns what a handler that Within answered without calls
// once it ends: it starts the finish callbacks of r's request, which Within held
// for the handler, and then the handler's own cleanup. They start as background
// work, keeping r's values without its cancellation or transaction. Nothing
// tracks the handler while it runs, so shutdown doesn't wait for it.
func (k *Kernel) finishAbandoned(r *Request, own *cleanup) func() {
	finisher, cleanup := r.state.finisher, r.state.cleanup
	method, path := r.Method, r.URL.Path
	// A test's transaction is also the request's, and the test goes on while
	// the callbacks run, so they take turns in it.
	ctx := db.Concurrent(context.WithoutCancel(db.Outside(r.Context())))
	run := func(ctx context.Context) {
		// The server logs a panic in the kernel, except for the one that
		// aborts a response, but here it would end the process.
		defer func() {
			if value := recover(); value != nil && value != http.ErrAbortHandler {
				err := &PanicError{Value: value, Stack: callsite.Stack()}
				k.logger().ErrorContext(ctx, err.Error(), "method", method, "path", path, "stack", string(err.Stack))
			}
		}()
		finisher.Release(ctx, func() { own.moveInto(cleanup) })
	}

	return func() {
		if start := k.Background; start != nil {
			start(ctx, run)
		} else {
			go run(ctx)
		}
	}
}

// background runs work in a goroutine once ctx's transaction commits, keeping
// ctx's values without its cancellation or transaction, and reports any error
// or panic unless the shutdown deadline ended the work.
func (k *Kernel) background(ctx context.Context, work func(ctx context.Context) error, report func(ctx context.Context, err error)) {
	run := func(ctx context.Context) {
		var span trace.Span
		if tracer := telemetry.Child(ctx); tracer != nil {
			ctx, span = tracer.Start(ctx, "background")
		}
		err := func() (err error) {
			defer func() {
				if value := recover(); value != nil {
					err = recovered(value)
				}
			}()

			ctx, finish := scope.WithFinish(ctx)
			defer finish.Close(ctx)

			return work(ctx)
		}()
		var failed error
		if err != nil && !(ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrShutdown)) {
			report(ctx, err)
			failed = err
		}
		if span != nil {
			telemetry.End(span, failed)
		}
	}

	// In a transaction, the work starts once the outermost transaction
	// commits, so it reads what the transaction wrote, and a rollback
	// discards it.
	err := db.AfterCommit(ctx, func(ctx context.Context) error {
		ctx = context.WithoutCancel(ctx)
		if start := k.Background; start != nil {
			start(ctx, run)
		} else {
			go run(ctx)
		}

		return nil
	})
	if err != nil {
		report(ctx, err)
	}
}
