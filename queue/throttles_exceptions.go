package queue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"go.laravel.com/internal/scope"
)

// throttlePrefix starts the cache keys of [ThrottlesExceptions], as in
// Laravel.
const throttlePrefix = "laravel_throttles_exceptions:"

// throttleRetryMargin is added to the wait of a job that is released while
// its errors are throttled, so it comes back after the count has expired, as
// in Laravel.
const throttleRetryMargin = 3 * time.Second

// ThrottleOption configures [ThrottlesExceptions].
type ThrottleOption func(t *throttle)

type throttle struct {
	maxAttempts int
	decay       time.Duration
	prefix      string
	key         string
	byJob       bool
	backoff     func(err error) time.Duration
	when        func(err error) bool
	report      func(err error) bool
	deleteWhen  []func(err error) bool
	failWhen    []func(err error) bool
}

// ThrottlesExceptions returns a [Middleware] that stops running a job whose
// handler keeps returning errors, such as one that calls an unstable
// third-party service. Each error the handler returns is counted, and the job
// is released to try again. Once maxAttempts errors have been counted within
// decay of the first, later attempts are released without running the
// handler until decay has passed. A successful attempt clears the count:
//
//	func (j SyncContacts) Middleware() []queue.Middleware {
//		return []queue.Middleware{
//			queue.ThrottlesExceptions(10, 5*time.Minute, queue.Backoff(time.Minute)),
//		}
//	}
//
// A maxAttempts or decay of zero or less uses Laravel's defaults of 10 errors
// in 10 minutes. Because every attempt is released, give the job a
// [Options.RetryFor] rather than relying on [Options.Tries].
//
// Errors are counted under the job's name, so every job of the same type
// shares one count; use [By] or [ByJob] to count them separately. The count
// lives in the application's default cache, so a Redis cache store shares it
// between every worker.
//
// Returning [Release], [Delete], or [Fail], or a rate limit's
// *rate.TooManyAttemptsError, is not counted as an error: like a success, it
// clears the count and the worker handles it as usual.
func ThrottlesExceptions(maxAttempts int, decay time.Duration, options ...ThrottleOption) Middleware {
	t := &throttle{maxAttempts: maxAttempts, decay: decay, prefix: throttlePrefix}
	if t.maxAttempts <= 0 {
		t.maxAttempts = 10
	}
	if t.decay <= 0 {
		t.decay = 10 * time.Minute
	}
	for _, option := range options {
		option(t)
	}

	return t.handle
}

// By counts the errors under key rather than under the job's name, so jobs
// that share a key, of any type, share one count.
func By(key string) ThrottleOption {
	return func(t *throttle) { t.key = key }
}

// ByJob counts the errors of each dispatched job separately, under its
// [JobID], rather than under the job's name.
func ByJob() ThrottleOption {
	return func(t *throttle) { t.byJob = true }
}

// WithPrefix replaces the "laravel_throttles_exceptions:" prefix of the
// count's cache key.
func WithPrefix(prefix string) ThrottleOption {
	return func(t *throttle) { t.prefix = prefix }
}

// Backoff sets how long a job is released for after an error that's counted,
// while the count is below its maximum. The default is zero, which makes the
// job available again at once.
func Backoff(delay time.Duration) ThrottleOption {
	return BackoffWith(func(error) time.Duration { return delay })
}

// BackoffWith sets how long a job is released for after an error that's
// counted, depending on the error.
func BackoffWith(delay func(err error) time.Duration) ThrottleOption {
	return func(t *throttle) { t.backoff = delay }
}

// When limits the errors that are counted to those for which counted returns
// true. Any other error is returned unchanged, so the worker retries or fails
// the job as usual.
func When(counted func(err error) bool) ThrottleOption {
	return func(t *throttle) { t.when = counted }
}

// DeleteWhen deletes the job, as [Delete] does, when it returns an error for
// which matches returns true, instead of counting the error. Each call adds a
// check, and any check that matches deletes the job.
func DeleteWhen(matches func(err error) bool) ThrottleOption {
	return func(t *throttle) { t.deleteWhen = append(t.deleteWhen, matches) }
}

// FailWhen fails the job for good, as [Fail] does, when it returns an error
// for which matches returns true, instead of counting the error. Each call
// adds a check, and any check that matches fails the job.
func FailWhen(matches func(err error) bool) ThrottleOption {
	return func(t *throttle) { t.failWhen = append(t.failWhen, matches) }
}

// Report reports the handler's errors to the application's error reporting,
// as laravel.Report does, before they are counted. Pass a function to report
// only the errors for which it returns true.
func Report(when ...func(err error) bool) ThrottleOption {
	return func(t *throttle) {
		t.report = func(err error) bool {
			for _, report := range when {
				if report != nil && !report(err) {
					return false
				}
			}

			return true
		}
	}
}

func (t *throttle) handle(ctx context.Context, next func(ctx context.Context) error) error {
	c := from(ctx, "queue.ThrottlesExceptions").shared.cache
	key := t.cacheKey(ctx)
	timer := key + ":timer"

	count, _, err := c.Get[int64](ctx, key)
	if err != nil {
		return err
	}
	if count >= int64(t.maxAttempts) {
		availableAt, open, err := c.Get[int64](ctx, timer)
		if err != nil {
			return err
		}
		if open {
			wait := max(time.UnixMilli(availableAt).Sub(scope.Now(ctx)), 0)
			return Release(wait + throttleRetryMargin)
		}
		if err := c.Forget(ctx, key); err != nil {
			return err
		}
	}

	handled := next(ctx)
	if !counts(handled) {
		if err := t.clear(ctx, key, timer); err != nil {
			return err
		}
		return handled
	}

	if t.when != nil && !t.when(handled) {
		return handled
	}
	if t.report != nil && t.report(handled) {
		if app, ok := scope.Find[interface {
			Report(ctx context.Context, err error)
		}](ctx); ok {
			app.Report(ctx, handled)
		}
	}
	for _, matches := range t.deleteWhen {
		if matches(handled) {
			return Delete()
		}
	}
	for _, matches := range t.failWhen {
		if matches(handled) {
			return Fail(handled)
		}
	}

	if err := t.hit(ctx, key, timer); err != nil {
		return err
	}
	var backoff time.Duration
	if t.backoff != nil {
		backoff = t.backoff(handled)
	}

	return Release(backoff)
}

// counts reports whether a handler's err is an error to count, rather than
// a success or a release, deletion, or failure that the job asked for.
func counts(err error) bool {
	if _, limited := rateLimited(err); limited {
		return false
	}
	res := ended(err)

	return res.kind == ranFailed && res.retry
}

// cacheKey returns where the count is kept: under the key from [By], the
// job's ID for [ByJob], or else a hash of the job's name.
func (t *throttle) cacheKey(ctx context.Context) string {
	switch {
	case t.key != "":
		return t.prefix + t.key
	case t.byJob:
		return t.prefix + string(AttemptOf(ctx).ID())
	}
	hash := sha256.Sum256([]byte(AttemptOf(ctx).Name()))

	return t.prefix + hex.EncodeToString(hash[:16])
}

// hit counts one error. The count and the time it's cleared at last for
// decay from the first error, as with Laravel's rate limiter.
func (t *throttle) hit(ctx context.Context, key, timer string) error {
	c := from(ctx, "queue.ThrottlesExceptions").shared.cache
	availableAt := scope.Now(ctx).Add(t.decay).UnixMilli()
	if _, err := c.Add(ctx, timer, availableAt, t.decay); err != nil {
		return err
	}
	_, err := c.IncrementOrAdd(ctx, key, 1, t.decay)

	return err
}

func (t *throttle) clear(ctx context.Context, key, timer string) error {
	c := from(ctx, "queue.ThrottlesExceptions").shared.cache
	if err := c.Forget(ctx, key); err != nil {
		return err
	}

	return c.Forget(ctx, timer)
}
