package queue

import (
	"context"
	"errors"
	"time"
)

// Condition is what [SkipWhen], [SkipUnless], [ReleaseWhen], and
// [ReleaseUnless] test: a bool, or a function the middleware calls with the
// attempt's context each time the job runs.
type Condition interface {
	bool | func(ctx context.Context) bool
}

// holds reports whether cond is true for the attempt of ctx.
func holds[C Condition](ctx context.Context, cond C) bool {
	switch c := any(cond).(type) {
	case func(ctx context.Context) bool:
		return c != nil && c(ctx)
	case bool:
		return c
	}

	return false
}

// SkipWhen returns middleware that skips the job when cond is true: the job
// doesn't run, and the attempt ends as if it had succeeded, so the job leaves
// the queue and its chain continues. Pass a bool, or a function to decide
// when the job runs:
//
//	func (j SendNewsletter) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.SkipWhen(j.Unsubscribed)}
//	}
func SkipWhen[C Condition](cond C) Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		if holds(ctx, cond) {
			return nil
		}

		return next(ctx)
	}
}

// SkipUnless returns middleware that skips the job unless cond is true, as
// [SkipWhen] skips it when cond is true.
func SkipUnless[C Condition](cond C) Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		if !holds(ctx, cond) {
			return nil
		}

		return next(ctx)
	}
}

// ReleaseWhen returns middleware that puts the job back on its queue without
// running it when cond is true, as [Release] would. The job is available
// again after delay, or at once when no delay is given:
//
//	func (j SyncContacts) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.ReleaseWhen(j.ProviderPaused, time.Minute)}
//	}
//
// Each release counts toward [Options.Tries].
func ReleaseWhen[C Condition](cond C, delay ...time.Duration) Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		if holds(ctx, cond) {
			return Release(releaseDelay(delay))
		}

		return next(ctx)
	}
}

// ReleaseUnless returns middleware that puts the job back on its queue unless
// cond is true, as [ReleaseWhen] releases it when cond is true.
func ReleaseUnless[C Condition](cond C, delay ...time.Duration) Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		if !holds(ctx, cond) {
			return Release(releaseDelay(delay))
		}

		return next(ctx)
	}
}

func releaseDelay(delay []time.Duration) time.Duration {
	if len(delay) == 0 {
		return 0
	}

	return delay[0]
}

// SkipIfBatchCancelled returns middleware that deletes the job without
// running it when its batch has been cancelled, as [Delete] would. The worker
// already skips the jobs of a cancelled batch when it reserves them; this
// middleware checks again as the attempt starts, which covers a batch
// cancelled while the job waited behind other middleware, and attempts run
// with [Queue.Attempt]. A job outside a batch runs as usual.
func SkipIfBatchCancelled() Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		a := AttemptOf(ctx)
		if a.batch == "" || a.q == nil || a.q.shared.cfg.Batches == nil {
			return next(ctx)
		}
		cancelled, err := a.q.shared.cfg.Batches.cancelled(ctx, a.batch)
		switch {
		case err != nil:
			return err
		case cancelled:
			return Delete()
		}

		return next(ctx)
	}
}

// FailOnError returns middleware that fails the job for good, without
// retrying it, when the job returns an error that matches one of targets by
// [errors.Is]. Other errors are retried as usual:
//
//	func (j ChargeCard) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.FailOnError(ErrCardDeclined, ErrAccountClosed)}
//	}
//
// To match an error by its type, use [FailOnErrorType]; to decide with the
// job's own fields, use [FailOnErrorFunc].
func FailOnError(targets ...error) Middleware {
	return FailOnErrorFunc(func(err error) bool {
		for _, target := range targets {
			if errors.Is(err, target) {
				return true
			}
		}

		return false
	})
}

// FailOnErrorType returns middleware that fails the job for good, without
// retrying it, when the job returns an error of type E, found by [errors.As]:
//
//	queue.FailOnErrorType[*json.SyntaxError]()
func FailOnErrorType[E error]() Middleware {
	return FailOnErrorFunc(func(err error) bool {
		_, ok := errors.AsType[E](err)
		return ok
	})
}

// FailOnErrorFunc returns middleware that fails the job for good, without
// retrying it, when match reports true for the error the job returns. Since
// the job's Middleware method builds the middleware, match may read the job's
// fields:
//
//	func (j ImportFeed) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.FailOnErrorFunc(func(err error) bool {
//			return j.Source == "legacy"
//		})}
//	}
//
// A panic in the job reaches match as a [*PanicError]. match isn't called for
// [Release], [Delete], [Fail], or a rate limit's refusal, which already say
// how the attempt ends.
func FailOnErrorFunc(match func(err error) bool) Middleware {
	return func(ctx context.Context, next func(ctx context.Context) error) error {
		err := runSafely(ctx, next)
		if err != nil && context.Cause(ctx) != nil && errors.Is(err, ctx.Err()) {
			err = context.Cause(ctx)
		}
		if r := ended(err); r.kind != ranFailed || !r.retry {
			return err
		}
		if _, limited := rateLimited(err); limited {
			return err
		}
		if match != nil && match(err) {
			return Fail(err)
		}

		return err
	}
}
