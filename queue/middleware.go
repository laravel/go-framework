package queue

import (
	"context"
	"reflect"
	"time"
)

// defaultOverlapExpiry is how long a [WithoutOverlapping] lock lasts when
// [ExpireAfter] doesn't say, in case the worker holding it dies.
const defaultOverlapExpiry = 24 * time.Hour

// overlapPrefix begins every [WithoutOverlapping] lock's key, as in Laravel.
const overlapPrefix = "laravel-queue-overlap:"

// OverlapOption configures [WithoutOverlapping].
type OverlapOption func(*overlap)

type overlap struct {
	key          string
	prefix       string
	releaseAfter time.Duration
	release      bool
	expiresAfter time.Duration
	shared       bool
}

func newOverlap(key string, options []OverlapOption) *overlap {
	o := &overlap{key: key, prefix: overlapPrefix, release: true, expiresAfter: defaultOverlapExpiry}
	for _, option := range options {
		option(o)
	}

	return o
}

// lockKey is the cache key of the lock for the job named name.
func (o *overlap) lockKey(name string) string {
	if o.shared {
		return o.prefix + o.key
	}

	return o.prefix + name + ":" + o.key
}

// ReleaseAfter releases an overlapping job back to its queue to run again
// after d, instead of right away.
func ReleaseAfter(d time.Duration) OverlapOption {
	return func(o *overlap) { o.releaseAfter, o.release = max(d, 0), true }
}

// DontRelease skips an overlapping job instead of releasing it: the job ends
// as if it had succeeded, without running Handle.
func DontRelease() OverlapOption {
	return func(o *overlap) { o.release = false }
}

// ExpireAfter frees the lock after d even if the job holding it hasn't
// finished, such as when its worker died. Without it, or with a d that isn't
// positive, the lock expires after 24 hours.
func ExpireAfter(d time.Duration) OverlapOption {
	return func(o *overlap) {
		if d > 0 {
			o.expiresAfter = d
		}
	}
}

// Shared shares the lock with every job that uses the same key, whatever its
// type, instead of only with jobs of the same name.
func Shared() OverlapOption {
	return func(o *overlap) { o.shared = true }
}

// OverlapPrefix replaces the "laravel-queue-overlap:" prefix of the lock's
// cache key.
func OverlapPrefix(prefix string) OverlapOption {
	return func(o *overlap) { o.prefix = prefix }
}

// WithoutOverlapping returns middleware that stops jobs with the same name
// and key from running at the same time. It holds a lock in the queue's
// cache while the job runs, and releases it when the job returns, fails, or
// panics. A job that finds the lock taken is released back to its queue, to
// run again after its [ReleaseAfter] delay, or skipped with [DontRelease]:
//
//	func (j UpdateCreditRating) Middleware() []queue.Middleware {
//		return []queue.Middleware{
//			queue.WithoutOverlapping(strconv.FormatInt(j.UserID, 10), queue.ReleaseAfter(time.Minute)),
//		}
//	}
//
// The lock is shared across every worker that uses the same cache store.
func WithoutOverlapping(key string, options ...OverlapOption) Middleware {
	o := newOverlap(key, options)

	return func(ctx context.Context, next func(ctx context.Context) error) error {
		a := AttemptOf(ctx)
		lock := a.q.shared.cache.Lock(o.lockKey(a.name), o.expiresAfter)
		ran, err := lock.Run(ctx, next)
		switch {
		case ran || err != nil:
			return err
		case o.release:
			return Release(o.releaseAfter)
		}

		return nil
	}
}

// OverlapKey returns the cache key of the lock that [WithoutOverlapping]
// with key and options holds while job runs: the prefix, the job's name, and
// the key, or only the prefix and the key when the lock is [Shared]. Use it
// to inspect or release the lock with the queue's cache:
//
//	key := queue.OverlapKey(jobs.UpdateCreditRating{}, "42")
//	err := cache.RestoreLock(ctx, key, "").ForceRelease(ctx)
func OverlapKey(job any, key string, options ...OverlapOption) string {
	name := ""
	if named, ok := job.(interface{ JobName() string }); ok {
		name = named.JobName()
	} else if job != nil {
		name = defaultName(reflect.TypeOf(job))
	}

	return newOverlap(key, options).lockKey(name)
}
