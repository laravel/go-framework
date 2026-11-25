package cache

import (
	"bytes"
	"context"
	"maps"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// MemoryStore keeps values in the process's memory, for as long as the
// process runs. Each process has its own, so use a [DatabaseStore] when
// several servers should share values and locks.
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

// NewMemoryStore returns an empty memory store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{values: map[string]entry{}, locks: map[string]entry{}, swept: time.Now()}
}

func (m *MemoryStore) Get(ctx context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if e, ok := m.values[key]; ok && e.live(scope.Now(ctx)) {
		return e.value, nil
	}

	return nil, nil
}

func (m *MemoryStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := scope.Now(ctx)
	m.sweep(now)
	m.values[key] = entry{value: bytes.Clone(value), expires: now.Add(ttl)}

	return nil
}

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

func (m *MemoryStore) Forget(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.values, key)

	return nil
}

func (m *MemoryStore) Flush(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	clear(m.values)

	return nil
}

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

// DiscardStore keeps nothing. Every read misses, which turns caching off,
// and its locks exclude nothing.
type DiscardStore struct{}

func (DiscardStore) Get(context.Context, string) ([]byte, error) { return nil, nil }

func (DiscardStore) Put(context.Context, string, []byte, time.Duration) error { return nil }

// CompareAndSwap reports true, as though it stored the value and the value
// expired at once.
func (DiscardStore) CompareAndSwap(context.Context, string, []byte, []byte, time.Duration) (bool, error) {
	return true, nil
}

func (DiscardStore) Increment(context.Context, string, int64) (int64, bool, error) {
	return 0, false, nil
}

func (DiscardStore) Forget(context.Context, string) error { return nil }

func (DiscardStore) Flush(context.Context) error { return nil }

func (DiscardStore) AcquireLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (DiscardStore) ReleaseLock(context.Context, string, string) (bool, error) { return true, nil }

// LockOwner reports that nobody holds the lock, because the store keeps no
// locks.
func (DiscardStore) LockOwner(context.Context, string) (string, error) { return "", nil }
