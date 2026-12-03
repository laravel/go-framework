package cache

import (
	"bytes"
	"context"
	"maps"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// MemoryStore stores cache entries and locks in process memory for the
// lifetime of the process. Because entries are not shared across servers, use
// [DatabaseStore] or Redis in multi-process deployments. All methods on
// MemoryStore are safe for concurrent use.
type MemoryStore struct {
	mu     sync.Mutex
	values map[string]entry
	locks  map[string]entry
	// swept is when expired entries were last removed.
	swept time.Time
}

type entry struct {
	value   []byte
	expires time.Time
}

func (e entry) live(now time.Time) bool {
	return now.Before(e.expires)
}

// NewMemoryStore creates an empty [MemoryStore].
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{values: map[string]entry{}, locks: map[string]entry{}, swept: time.Now()}
}

// Get returns a copy of the raw bytes stored under key, or nil if the key is
// missing or has expired. A caller may change the returned slice without
// changing the cached value or racing another reader.
func (m *MemoryStore) Get(ctx context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if e, ok := m.values[key]; ok && e.live(scope.Now(ctx)) {
		return bytes.Clone(e.value), nil
	}

	return nil, nil
}

// Put stores a copy of value under key for ttl.
func (m *MemoryStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := scope.Now(ctx)
	m.sweep(now)
	m.values[key] = entry{value: bytes.Clone(value), expires: now.Add(ttl)}

	return nil
}

// CompareAndSwap atomically replaces key with value for ttl if the current
// unexpired bytes match old, or if old is nil and key is absent or expired. It
// reports whether the swap succeeded.
func (m *MemoryStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := scope.Now(ctx)
	current, ok := m.values[key]
	ok = ok && current.live(now)
	if old == nil && ok || old != nil && (!ok || !bytes.Equal(current.value, old)) {
		return false, nil
	}
	m.sweep(now)
	m.values[key] = entry{value: bytes.Clone(value), expires: now.Add(ttl)}

	return true, nil
}

// Increment atomically adds by to an existing unexpired integer entry and
// returns the new total and true. If key is absent or expired, Increment
// returns 0, false, nil. If the stored value is not an integer, Increment
// returns [ErrNotInteger].
func (m *MemoryStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	current, ok := m.values[key]
	if !ok || !current.live(scope.Now(ctx)) {
		return 0, false, nil
	}
	value, n, err := incremented(current.value, by)
	if err != nil {
		return 0, false, err
	}
	m.values[key] = entry{value: value, expires: current.expires}

	return n, true, nil
}

// Forget removes key from memory.
func (m *MemoryStore) Forget(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.values, key)

	return nil
}

// Flush removes all cached values from memory.
func (m *MemoryStore) Flush(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	clear(m.values)

	return nil
}

// AcquireLock acquires the named lock for owner for ttl unless another owner
// currently holds it, or extends it if owner already holds it. It reports
// whether owner now holds the lock.
func (m *MemoryStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := scope.Now(ctx)
	if held, ok := m.locks[name]; ok && held.live(now) && string(held.value) != owner {
		return false, nil
	}
	m.sweep(now)
	m.locks[name] = entry{value: []byte(owner), expires: now.Add(ttl)}

	return true, nil
}

// ReleaseLock deletes the unexpired lock for name if owner holds it, or
// unconditionally when owner is empty. It reports whether a lock was removed.
func (m *MemoryStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	held, ok := m.locks[name]
	if !ok || !held.live(scope.Now(ctx)) || owner != "" && string(held.value) != owner {
		return false, nil
	}
	delete(m.locks, name)

	return true, nil
}

// LockOwner returns the current owner of the unexpired lock for name, or an
// empty string if the lock is not held.
func (m *MemoryStore) LockOwner(ctx context.Context, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if held, ok := m.locks[name]; ok && held.live(scope.Now(ctx)) {
		return string(held.value), nil
	}

	return "", nil
}

// sweep removes expired entries once a minute, so keys that are written
// once, such as a rate limit for each visitor's address, don't pile up.
func (m *MemoryStore) sweep(now time.Time) {
	if now.Sub(m.swept) < time.Minute {
		return
	}
	m.swept = now
	maps.DeleteFunc(m.values, func(_ string, e entry) bool { return !e.live(now) })
	maps.DeleteFunc(m.locks, func(_ string, e entry) bool { return !e.live(now) })
}

// DiscardStore is a no-op [Store] that discards all writes and misses every
// read. Use it to disable caching; its locks never block callers.
type DiscardStore struct{}

// Get always returns nil, nil.
func (DiscardStore) Get(context.Context, string) ([]byte, error) { return nil, nil }

// Put discards the value and returns nil.
func (DiscardStore) Put(context.Context, string, []byte, time.Duration) error { return nil }

// CompareAndSwap always reports true, as if the value was stored and expired
// immediately.
func (DiscardStore) CompareAndSwap(context.Context, string, []byte, []byte, time.Duration) (bool, error) {
	return true, nil
}

// Increment always reports a miss (0, false, nil).
func (DiscardStore) Increment(context.Context, string, int64) (int64, bool, error) {
	return 0, false, nil
}

// Forget does nothing and returns nil.
func (DiscardStore) Forget(context.Context, string) error { return nil }

// Flush does nothing and returns nil.
func (DiscardStore) Flush(context.Context) error { return nil }

// AcquireLock always succeeds and returns true, nil.
func (DiscardStore) AcquireLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

// ReleaseLock always succeeds and returns true, nil.
func (DiscardStore) ReleaseLock(context.Context, string, string) (bool, error) { return true, nil }

// LockOwner always returns an empty string because DiscardStore holds no locks.
func (DiscardStore) LockOwner(context.Context, string) (string, error) { return "", nil }
