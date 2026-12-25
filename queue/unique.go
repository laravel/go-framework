package queue

import (
	"context"
	"fmt"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/internal/telemetry"
)

// unboundedUniqueTTL is the lock lifetime for a job with Options.Unique and no
// explicit Options.UniqueFor. It fits every supported cache backend without
// overflowing duration arithmetic or database timestamp ranges.
const unboundedUniqueTTL = 100 * 365 * 24 * time.Hour

// uniqueLock holds a unique job's lock identity, lifetime in nanoseconds, and
// active owner token inside a queued payload.
type uniqueLock struct {
	ID    string `json:"id,omitempty"`
	TTL   int64  `json:"ttl"`
	Owner string `json:"owner,omitempty"`
}

func (u uniqueLock) ttl() time.Duration {
	return time.Duration(u.TTL)
}

func (u uniqueLock) key(job string) string {
	return fmt.Sprintf("laravel:unique:%d:%s:%s", len(job), job, u.ID)
}

func cloneUnique(u *uniqueLock) *uniqueLock {
	if u == nil {
		return nil
	}
	copied := *u

	return &copied
}

func (q *Queue) uniqueLock(job string, u *uniqueLock) *cache.AtomicLock {
	return q.shared.cache.Lock(u.key(job), u.ttl())
}

// acquireUnique acquires p's unique lock, records its owner token on p, and
// returns a release callback for error paths along with whether the lock was
// acquired. When another dispatch holds the lock, it returns (false, nil, nil).
func (q *Queue) acquireUnique(ctx context.Context, p *payload) (acquired bool, release func(), err error) {
	if p.Unique == nil {
		return true, nil, nil
	}
	lock := q.uniqueLock(p.Job, p.Unique)
	acquired, err = lock.Acquire(ctx)
	if err != nil {
		if ctx.Err() != nil {
			_, _ = lock.Release(ctx)
		}
		return false, nil, err
	}
	if !acquired {
		return false, nil, nil
	}
	p.Unique.Owner = lock.Owner()

	return true, func() {
		if _, releaseErr := lock.Release(ctx); releaseErr != nil {
			q.shared.logger.WarnContext(telemetry.LoggingError(ctx, releaseErr), "couldn't release a unique job lock", "job", p.Job, "error", releaseErr)
		}
	}, nil
}

// releaseUnique releases p's unique lock if this payload owns it and clears
// p.Unique so subsequent settlement steps do not release it again.
func (q *Queue) releaseUnique(ctx context.Context, p *payload) error {
	if p.Unique == nil || p.Unique.Owner == "" {
		return nil
	}
	_, err := q.shared.cache.RestoreLock(p.Unique.key(p.Job), p.Unique.Owner).Release(ctx)
	if err != nil {
		return err
	}
	p.Unique = nil

	return nil
}

// releaseUniqueBestEffort releases p's unique lock after a worker settles a
// job, logging any cache error without failing job settlement.
func (q *Queue) releaseUniqueBestEffort(ctx context.Context, p *payload) {
	if err := q.releaseUnique(ctx, p); err != nil {
		q.shared.logger.WarnContext(telemetry.LoggingError(ctx, err), "couldn't release a unique job lock", "job", p.Job, "error", err)
	}
}
