package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// failoverCooldown is how long the failover store skips a store that
// failed before it tries the store again.
const failoverCooldown = 10 * time.Second

// FailoverStore keeps values in the first of several stores that works, so
// the cache keeps answering while one of them is down. When a store fails,
// the operation moves on to the next, and later operations skip the failed
// store for 10 seconds before one of them tries it again. The last store is
// always tried. The first failure of each store is logged with
// [slog.Default], which laravel.Run sets to the application's logger.
//
// Locks stay in the first store and don't fail over: a lock taken in
// another store during an outage would let a second owner take it in the
// first store once that recovers.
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

// NewFailoverStore returns a store that tries stores in order, such as a
// Redis store, then a database store. It panics without a store.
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
	var errs []error
	last := len(f.members) - 1
	for i, member := range f.members {
		if i < last && member.skip() {
			continue
		}

		result, err := op(member.store)
		switch {
		case err == nil || errors.Is(err, ErrNotInteger):
			member.recovered()
			return result, err
		case ctx.Err() != nil:
			return result, err
		}
		if member.failed() {
			slog.WarnContext(ctx, fmt.Sprintf("%T failed, so the failover cache store moved on to its next store: %v", member.store, err))
		}
		errs = append(errs, err)
	}

	var zero T
	return zero, errors.Join(errs...)
}

// skip reports whether the store failed less than the cooldown ago. Once
// the cooldown passes, the first operation to ask tries the store, and the
// others skip it for another cooldown.
func (m *failoverMember) skip() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	switch {
	case m.retryAt.IsZero():
		return false
	case now.Before(m.retryAt):
		return true
	default:
		m.retryAt = now.Add(failoverCooldown)
		return false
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

func (f *FailoverStore) Get(ctx context.Context, key string) ([]byte, error) {
	return f.attempt(ctx, func(s Store) ([]byte, error) { return s.Get(ctx, key) })
}

func (f *FailoverStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Put(ctx, key, value, ttl) })

	return err
}

func (f *FailoverStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	return f.attempt(ctx, func(s Store) (bool, error) { return s.CompareAndSwap(ctx, key, old, value, ttl) })
}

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

func (f *FailoverStore) Forget(ctx context.Context, key string) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Forget(ctx, key) })

	return err
}

// Flush removes every value from the first store that works.
func (f *FailoverStore) Flush(ctx context.Context) error {
	_, err := f.attempt(ctx, func(s Store) (struct{}, error) { return struct{}{}, s.Flush(ctx) })

	return err
}

func (f *FailoverStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	return f.members[0].store.AcquireLock(ctx, name, owner, ttl)
}

func (f *FailoverStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	return f.members[0].store.ReleaseLock(ctx, name, owner)
}

func (f *FailoverStore) LockOwner(ctx context.Context, name string) (string, error) {
	return f.members[0].store.LockOwner(ctx, name)
}

// Prune prunes each of its stores that's a [PruningStore].
func (f *FailoverStore) Prune(ctx context.Context) error {
	var errs []error
	for _, member := range f.members {
		if pruning, ok := member.store.(PruningStore); ok {
			errs = append(errs, pruning.Prune(ctx))
		}
	}

	return errors.Join(errs...)
}
