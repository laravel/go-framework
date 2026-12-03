package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.laravel.com/internal/telemetry"
)

// failoverCooldown is how long the failover store skips a store that
// failed before it tries the store again.
const failoverCooldown = 10 * time.Second

// FailoverStore tries a list of [Store] backends in order so caching keeps
// working when a primary backend is unavailable. When a store fails,
// FailoverStore logs the initial failure with [slog.Default], falls through to
// the next store, and skips the failed store for 10 seconds before retrying it.
// The final store is always attempted.
//
// Distributed locks always use the first store and never fail over, because
// acquiring a lock in a fallback store during an outage would allow two
// processes to hold the same lock once the primary recovers.
type FailoverStore struct {
	members []*failoverMember
}

type failoverMember struct {
	store Store

	mu sync.Mutex
	// retryAt is when an operation may try the store again after it
	// failed. It's zero while the store works.
	retryAt time.Time
}

// NewFailoverStore creates a [FailoverStore] that attempts stores in order,
// such as Redis followed by the database store. It panics if no stores are
// provided.
func NewFailoverStore(stores ...Store) *FailoverStore {
	if len(stores) == 0 {
		panic("cache: a failover store needs at least one store")
	}
	f := &FailoverStore{}
	for _, store := range stores {
		f.members = append(f.members, &failoverMember{store: store})
	}

	return f
}

// attempt runs op on each store in turn until one answers. An error that
// says nothing about the store, such as a canceled context or a value that
// isn't an integer, is returned at once.
func (f *FailoverStore) attempt[T any](ctx context.Context, op func(Store) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}

	var errs []error
	last := len(f.members) - 1
	for i, member := range f.members {
		var previous, probeUntil time.Time
		if i < last {
			var skipped bool
			if skipped, previous, probeUntil = member.skip(); skipped {
				continue
			}
		}

		result, err := op(member.store)
		switch {
		case err == nil || errors.Is(err, ErrNotInteger):
			member.recovered()
			return result, err
		case ctx.Err() != nil:
			if !probeUntil.IsZero() {
				member.cancelProbe(previous, probeUntil)
			}
			return result, err
		}
		if member.failed() {
			slog.WarnContext(telemetry.LoggingError(ctx, err), fmt.Sprintf("%T failed, so the failover cache store moved on to its next store: %v", member.store, err))
		}
		errs = append(errs, err)
	}

	var zero T
	return zero, errors.Join(errs...)
}

// skip reports whether the store failed less than the cooldown ago. Once
// the cooldown passes, the first operation to ask tries the store, and the
// others skip it for another cooldown; previous and probeUntil record the
// replaced and new deadlines so a canceled probe can restore previous.
func (m *failoverMember) skip() (skipped bool, previous, probeUntil time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	switch {
	case m.retryAt.IsZero():
		return false, time.Time{}, time.Time{}
	case now.Before(m.retryAt):
		return true, time.Time{}, time.Time{}
	default:
		previous = m.retryAt
		probeUntil = now.Add(failoverCooldown)
		m.retryAt = probeUntil
		return false, previous, probeUntil
	}
}

// cancelProbe restores previous when a probe's context is canceled before
// the store answers, provided no concurrent operation has already updated
// retryAt.
func (m *failoverMember) cancelProbe(previous, probeUntil time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.retryAt.Equal(probeUntil) {
		m.retryAt = previous
	}
}

// failed skips the store for a cooldown, and reports whether it worked
// until now.
func (m *failoverMember) failed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	working := m.retryAt.IsZero()
	m.retryAt = time.Now().Add(failoverCooldown)

	return working
}

func (m *failoverMember) recovered() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.retryAt = time.Time{}
}

// Get reads key from the first healthy store.
func (f *FailoverStore) Get(ctx context.Context, key string) ([]byte, error) {
	return f.attempt(ctx, func(s Store) ([]byte, error) { return s.Get(ctx, key) })
}

// Put writes value under key for ttl in the first healthy store.
func (f *FailoverStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Put(ctx, key, value, ttl) })

	return err
}

// CompareAndSwap runs [Store.CompareAndSwap] on the first healthy store.
func (f *FailoverStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	return f.attempt(ctx, func(s Store) (bool, error) { return s.CompareAndSwap(ctx, key, old, value, ttl) })
}

// Increment runs [Store.Increment] on the first healthy store.
func (f *FailoverStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	type result struct {
		total int64
		found bool
	}
	r, err := f.attempt(ctx, func(s Store) (result, error) {
		total, found, err := s.Increment(ctx, key, by)
		return result{total, found}, err
	})

	return r.total, r.found, err
}

// Forget removes key from the first healthy store.
func (f *FailoverStore) Forget(ctx context.Context, key string) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Forget(ctx, key) })

	return err
}

// Flush clears all cached values from the first healthy store.
func (f *FailoverStore) Flush(ctx context.Context) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Flush(ctx) })

	return err
}

// AcquireLock acquires the named lock on the primary (first) store without
// failing over.
func (f *FailoverStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	return f.members[0].store.AcquireLock(ctx, name, owner, ttl)
}

// ReleaseLock releases the named lock on the primary (first) store without
// failing over.
func (f *FailoverStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	return f.members[0].store.ReleaseLock(ctx, name, owner)
}

// LockOwner returns the lock owner from the primary (first) store without
// failing over.
func (f *FailoverStore) LockOwner(ctx context.Context, name string) (string, error) {
	return f.members[0].store.LockOwner(ctx, name)
}

// Prune runs [PruningStore.Prune] on every member store that implements
// [PruningStore], returning any errors joined together.
func (f *FailoverStore) Prune(ctx context.Context) error {
	var errs []error
	for _, member := range f.members {
		if pruning, ok := member.store.(PruningStore); ok {
			errs = append(errs, pruning.Prune(ctx))
		}
	}

	return errors.Join(errs...)
}
