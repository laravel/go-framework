package queue

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"go.laravel.com/rate"
)

// MiddlewareOption configures what a built-in job middleware, such as
// [RateLimited], does with a job it holds back.
type MiddlewareOption func(*middlewareOptions)

type middlewareOptions struct {
	dontRelease  bool
	releaseAfter time.Duration
}

// DontRelease deletes a job that the middleware holds back, without running
// it or recording it as failed, instead of releasing it back onto its queue.
func DontRelease() MiddlewareOption {
	return func(o *middlewareOptions) { o.dontRelease = true }
}

// ReleaseAfter releases a job that the middleware holds back for delay,
// instead of for the wait the middleware works out itself. A delay of zero
// or less keeps that wait.
func ReleaseAfter(delay time.Duration) MiddlewareOption {
	return func(o *middlewareOptions) { o.releaseAfter = delay }
}

// RateLimit is a [rate.Limit] that a job counts against, and the key it is
// counted under. Limits with different By values count separately, so a job
// may count against a limit for every tenant and a limit for one tenant:
//
//	[]queue.RateLimit{
//		{Limit: rate.PerHour(1000)},
//		{Limit: rate.PerHour(100), By: "team:" + strconv.FormatInt(j.TeamID, 10)},
//	}
//
// Give each limit with the same By a different span, such as
// [rate.PerMinute] and [rate.PerDay].
type RateLimit struct {
	// Limit is how many jobs may run within a span.
	Limit rate.Limit
	// By separates this limit's count from the other counts of the same
	// [RateLimited] name. Empty counts every job under the name together.
	By string
}

// RateLimited returns job middleware that lets a job run only while it is
// within the limits that limits returns, counted in the application's cache
// under name. Middleware with the same name shares its counts, wherever it
// is attached:
//
//	func (j SendNewsletter) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.RateLimited("newsletters", func(ctx context.Context) ([]queue.RateLimit, error) {
//			if j.Premium {
//				return nil, nil
//			}
//			return []queue.RateLimit{{Limit: rate.PerMinute(10), By: strconv.FormatInt(j.UserID, 10)}}, nil
//		})}
//	}
//
// No limits means the job runs unlimited. Every limit is checked before any
// is counted, so a job over one limit uses none of the others. A job over a
// limit doesn't run: the middleware returns the *rate.TooManyAttemptsError,
// which releases the job until the limit allows it, as described on
// [Middleware], or follows [ReleaseAfter] or [DontRelease] when given. An
// error from limits, or from the cache, fails the attempt.
func RateLimited(name string, limits func(ctx context.Context) ([]RateLimit, error), options ...MiddlewareOption) Middleware {
	var o middlewareOptions
	for _, option := range options {
		option(&o)
	}

	return func(ctx context.Context, next func(ctx context.Context) error) error {
		var list []RateLimit
		if limits != nil {
			var err error
			if list, err = limits(ctx); err != nil {
				return err
			}
		}
		for _, limit := range list {
			if limit.Limit == (rate.Limit{}) {
				return fmt.Errorf("queue: the rate limiter %q returned a zero rate.Limit; return no limits to run the job unlimited", name)
			}
		}

		// Check every limit before counting any, so a job held back by one
		// limit doesn't use up the others.
		var refused *rate.TooManyAttemptsError
		for _, limit := range list {
			_, err := rate.Check(ctx, rateLimitKey(name, limit.By), limit.Limit)
			tooMany, over := errors.AsType[*rate.TooManyAttemptsError](err)
			switch {
			case over:
				if refused == nil || tooMany.RetryAfter > refused.RetryAfter {
					refused = tooMany
				}
			case err != nil:
				return err
			}
		}
		switch {
		case refused == nil:
		case o.dontRelease:
			return Delete()
		case o.releaseAfter > 0:
			return Release(o.releaseAfter)
		default:
			return refused
		}

		for _, limit := range list {
			if err := rate.Hit(ctx, rateLimitKey(name, limit.By), limit.Limit); err != nil {
				return err
			}
		}

		return next(ctx)
	}
}

// RateLimitedTo returns [RateLimited] middleware with one fixed limit, which
// every job using the middleware counts against together:
//
//	func (j SendNewsletter) Middleware() []queue.Middleware {
//		return []queue.Middleware{queue.RateLimitedTo("newsletters", rate.PerSecond(14))}
//	}
func RateLimitedTo(name string, limit rate.Limit, options ...MiddlewareOption) Middleware {
	return RateLimited(name, func(context.Context) ([]RateLimit, error) {
		return []RateLimit{{Limit: limit}}, nil
	}, options...)
}

// rateLimitKey is the rate key that counts name's jobs for by.
func rateLimitKey(name, by string) string {
	return "queue.RateLimited:" + strconv.Quote(name) + ":" + strconv.Quote(by)
}
