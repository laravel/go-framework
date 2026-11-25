package redis

import (
	"context"
	"errors"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/cache"
)

// CacheStore keeps the cache's values in Redis, each under its prefixed key
// as a string with a lifetime, and its locks on a second client, each under
// its prefixed name with its owner as the value. Flush empties the values'
// database, so give the values a database of their own, as the cache
// connection's REDIS_CACHE_DB does. Locks live elsewhere, so a flush
// doesn't release them.
type CacheStore struct {
	values Client
	locks  Client
}

var _ cache.ManyStore = (*CacheStore)(nil)

// NewCacheStore returns a store that keeps values through values and locks
// through locks, which may be the same client.
func NewCacheStore(values, locks Client) *CacheStore {
	return &CacheStore{values: values, locks: locks}
}

var increment = goredis.NewScript(`
if redis.call('exists', KEYS[1]) == 1 then
	return redis.call('incrby', KEYS[1], ARGV[1])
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

func (s *CacheStore) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := s.values.Get(ctx, key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}

	return value, err
}

func (s *CacheStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.values.Set(ctx, key, value, lifetime(ttl)).Err()
}

// GetMany reads the keys in one pipeline, which a cluster splits by node,
// so it works where MGET would fail on keys in different slots.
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

// PutMany writes the values in one pipeline.
func (s *CacheStore) PutMany(ctx context.Context, values map[string][]byte, ttl time.Duration) error {
	_, err := s.values.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
		for key, value := range values {
			pipe.Set(ctx, key, value, lifetime(ttl))
		}
		return nil
	})

	return err
}

func (s *CacheStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	compare := "0"
	if old != nil {
		compare = "1"
	}
	swapped, err := compareAndSwap.Run(ctx, s.values, []string{key}, compare, old, value, lifetime(ttl).Milliseconds()).Int()

	return swapped == 1, err
}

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

func (s *CacheStore) Forget(ctx context.Context, key string) error {
	return s.values.Del(ctx, key).Err()
}

// Flush empties the values' database, on every node of a cluster.
func (s *CacheStore) Flush(ctx context.Context) error {
	if cluster, ok := s.values.(*goredis.ClusterClient); ok {
		return cluster.ForEachMaster(ctx, func(ctx context.Context, node *goredis.Client) error {
			return node.FlushDB(ctx).Err()
		})
	}

	return s.values.FlushDB(ctx).Err()
}

func (s *CacheStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	acquired, err := acquireLock.Run(ctx, s.locks, []string{name}, owner, lifetime(ttl).Milliseconds()).Int()

	return acquired == 1, err
}

func (s *CacheStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	if owner == "" {
		deleted, err := s.locks.Del(ctx, name).Result()
		return deleted > 0, err
	}
	released, err := releaseLock.Run(ctx, s.locks, []string{name}, owner).Int()

	return released == 1, err
}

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
