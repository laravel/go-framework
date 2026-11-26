package redis

import (
	"context"
	"errors"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/cache"
)

// CacheStore stores cache values and distributed locks in Redis, implementing
// [cache.ManyStore].
//
// Values are stored as strings with an expiration time on the values client,
// while locks are stored on the locks client with the lock owner as the value.
// Because [CacheStore.Flush] clears the entire values database, configure a
// dedicated database for cache values (such as REDIS_CACHE_DB) and keep locks
// on a separate connection so flushing the cache does not release active locks.
type CacheStore struct {
	values Client
	locks  Client
}

var _ cache.ManyStore = (*CacheStore)(nil)

// NewCacheStore creates a [CacheStore] that stores cached values on values and
// distributed locks on locks. Both parameters may point to the same [Client].
func NewCacheStore(values, locks Client) *CacheStore {
	return &CacheStore{values: values, locks: locks}
}

var increment = goredis.NewScript(`
if redis.call('exists', KEYS[1]) == 1 then
	redis.call('incrby', KEYS[1], ARGV[1])
	return redis.call('get', KEYS[1])
end
return false
`)

var compareAndSwap = goredis.NewScript(`
local current = redis.call('get', KEYS[1])
if (ARGV[1] == '1' and current == ARGV[2]) or (ARGV[1] == '0' and not current) then
	redis.call('set', KEYS[1], ARGV[3], 'px', ARGV[4])
	return 1
end
return 0
`)

// acquireLock takes a free lock, or extends the lock its owner holds.
var acquireLock = goredis.NewScript(`
if redis.call('get', KEYS[1]) == ARGV[1] then
	return redis.call('pexpire', KEYS[1], ARGV[2])
end
if redis.call('set', KEYS[1], ARGV[1], 'nx', 'px', ARGV[2]) then
	return 1
end
return 0
`)

var releaseLock = goredis.NewScript(`
if redis.call('get', KEYS[1]) == ARGV[1] then
	return redis.call('del', KEYS[1])
end
return 0
`)

// Get returns the raw bytes stored under key, or nil if the key does not exist.
func (s *CacheStore) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := s.values.Get(ctx, key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}

	return value, err
}

// Put stores value under key and expires it after ttl. Durations shorter than
// one millisecond are rounded up to one millisecond.
func (s *CacheStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.values.Set(ctx, key, value, lifetime(ttl)).Err()
}

// GetMany fetches all requested keys in a single pipeline and returns their
// values in the same order, with nil for missing keys. Pipelining allows a
// Redis Cluster to split the batch across nodes where MGET would fail across
// hash slots.
func (s *CacheStore) GetMany(ctx context.Context, keys []string) ([][]byte, error) {
	commands := make([]*goredis.StringCmd, len(keys))
	_, err := s.values.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
		for i, key := range keys {
			commands[i] = pipe.Get(ctx, key)
		}
		return nil
	})
	if err != nil && !errors.Is(err, goredis.Nil) {
		return nil, err
	}

	values := make([][]byte, len(keys))
	for i, command := range commands {
		value, err := command.Bytes()
		switch {
		case errors.Is(err, goredis.Nil):
		case err != nil:
			return nil, err
		default:
			values[i] = value
		}
	}

	return values, nil
}

// PutMany stores every key-value pair in values in a single pipeline, expiring
// each entry after ttl.
func (s *CacheStore) PutMany(ctx context.Context, values map[string][]byte, ttl time.Duration) error {
	_, err := s.values.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
		for key, value := range values {
			pipe.Set(ctx, key, value, lifetime(ttl))
		}
		return nil
	})

	return err
}

// CompareAndSwap atomically replaces key with value and expires it after ttl if
// its current bytes match old, or if old is nil and key does not exist. It
// reports whether the swap succeeded.
func (s *CacheStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	compare := "0"
	if old != nil {
		compare = "1"
	}
	swapped, err := compareAndSwap.Run(ctx, s.values, []string{key}, compare, old, value, lifetime(ttl).Milliseconds()).Int()

	return swapped == 1, err
}

// Increment atomically adds by to an existing integer entry and returns the new
// total and true. If key does not exist, Increment returns 0, false, nil. If
// the stored value is not an integer, Increment returns [cache.ErrNotInteger].
func (s *CacheStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	total, err := increment.Run(ctx, s.values, []string{key}, by).Int64()
	switch {
	case errors.Is(err, goredis.Nil):
		return 0, false, nil
	case err != nil && strings.Contains(err.Error(), "not an integer"):
		return 0, false, cache.ErrNotInteger
	}

	return total, err == nil, err
}

// Forget removes key from Redis. Removing a missing key succeeds with no error.
func (s *CacheStore) Forget(ctx context.Context, key string) error {
	return s.values.Del(ctx, key).Err()
}

// Flush empties the cache values database. When backed by a Redis Cluster,
// Flush runs FLUSHDB on every master node.
func (s *CacheStore) Flush(ctx context.Context) error {
	if cluster, ok := s.values.(*goredis.ClusterClient); ok {
		return cluster.ForEachMaster(ctx, func(ctx context.Context, node *goredis.Client) error {
			return node.FlushDB(ctx).Err()
		})
	}

	return s.values.FlushDB(ctx).Err()
}

// AcquireLock atomically acquires the named lock for owner with expiration ttl,
// or extends its expiration if owner already holds it. It reports whether owner
// now holds the lock.
func (s *CacheStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	acquired, err := acquireLock.Run(ctx, s.locks, []string{name}, owner, lifetime(ttl).Milliseconds()).Int()

	return acquired == 1, err
}

// ReleaseLock deletes the named lock if owner holds it, or unconditionally when
// owner is empty. It reports whether a lock was removed.
func (s *CacheStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	if owner == "" {
		deleted, err := s.locks.Del(ctx, name).Result()
		return deleted > 0, err
	}
	released, err := releaseLock.Run(ctx, s.locks, []string{name}, owner).Int()

	return released == 1, err
}

// LockOwner returns the current owner of the named lock, or an empty string if
// the lock is not held.
func (s *CacheStore) LockOwner(ctx context.Context, name string) (string, error) {
	owner, err := s.locks.Get(ctx, name).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}

	return owner, err
}

// lifetime returns ttl, at least the millisecond that Redis counts in, so
// a positive ttl never means no expiry.
func lifetime(ttl time.Duration) time.Duration {
	return max(ttl, time.Millisecond).Round(time.Millisecond)
}
