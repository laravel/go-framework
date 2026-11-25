package web

import (
	"context"
	"errors"

	"go.laravel.com/db"
)

// Background runs work in a goroutine of its own, so the response doesn't
// wait for it, such as telling a webhook that an order shipped:
//
//	r.Background(func(ctx context.Context) error {
//		return webhooks.OrderShipped(ctx, order.ID)
//	})
//
// The work starts at once, or, in a transaction, once the outermost
// transaction commits, and a rollback discards it. Its context keeps the
// request's values, such as its ID for the log, but not its cancellation or
// its transaction, so the work carries on once the response has been sent.
// Read what the work needs from the request before you start it, since the
// request's body and uploads are gone once the handler returns.
//
// An error the work returns is reported as a handler's is, and a panic is
// recovered and reported. The server waits for the work when it shuts down,
// up to SERVER_SHUTDOWN_TIMEOUT, and work still running then has its
// context canceled with [ErrShutdown]. Nothing retries the work, and a
// crash loses it, so use a queued job for work that must happen.
func (r *Request) Background(work func(ctx context.Context) error) {
	r.state.kernel.background(r.Context(), work, r.Report)
}

// background runs work in a goroutine, once ctx's transaction commits, with
// ctx's values but not its cancellation or its transaction, and passes the work's error, or its
// panic, to report, unless the shutdown deadline ended the work.
func (k *Kernel) background(ctx context.Context, work func(ctx context.Context) error, report func(err error)) {
	run := func(ctx context.Context) {
		err := func() (err error) {
			defer func() {
				if value := recover(); value != nil {
					err = recovered(value)
				}
			}()

			return work(ctx)
		}()
		if err != nil && !(ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrShutdown)) {
			report(err)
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
		report(err)
	}
}
