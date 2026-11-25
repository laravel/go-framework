// Package cache keeps values for a while, so later requests read a stored
// result instead of doing slow work again.
//
// A [Cache] stores values in a [Store]: in memory, in a database table, in
// Redis, in the first of several stores that works, or nowhere. The
// package's functions, such as [Remember], use the cache of the
// application that their context carries, so a handler, a job, a command,
// and a test reach it the same way:
//
//	users, err := cache.Remember(r, "users:count", 10*time.Minute, func(ctx context.Context) (int, error) {
//		return db.Table("users").Count(ctx)
//	})
//
// Values are stored as JSON, so a value read back has the type you ask for
// with [Get].
package cache

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
)

// A Store keeps encoded values by key. The framework's stores are
// [MemoryStore], [DatabaseStore], [FailoverStore], [DiscardStore], and the
// redis package's CacheStore. A store of your own
// implements these methods, and [Cache] adds prefixes, encoding, and
// counters on top.
//
// A value whose lifetime has passed is missing: Get doesn't return it, and
// CompareAndSwap treats it as absent.
type Store interface {
	// Get returns the key's value, or nil when it has none.
	Get(ctx context.Context, key string) ([]byte, error)
	// Put stores the value for ttl, replacing any value the key has.
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// CompareAndSwap stores value for ttl only when the key's value is old,
	// or when the key has no value and old is nil, and reports whether it
	// stored it. The check and the write are one step, so of several
	// callers that race, one wins.
	CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error)
	// Increment adds by to the key's integer value, keeping its lifetime,
	// and returns the new value. It reports false when the key has no value.
	Increment(ctx context.Context, key string, by int64) (int64, bool, error)
	// Forget removes the key.
	Forget(ctx context.Context, key string) error
	// Flush removes every value.
	Flush(ctx context.Context) error
	// AcquireLock takes the named lock for owner for ttl, unless another
	// owner holds it, and reports whether owner holds it now.
	AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error)
	// ReleaseLock releases the named lock when owner holds it, or whoever
	// holds it when owner is "", and reports whether it released it.
	ReleaseLock(ctx context.Context, name, owner string) (bool, error)
	// LockOwner returns the owner that holds the named lock, or "" when
	// nobody holds it.
	LockOwner(ctx context.Context, name string) (string, error)
}

// A ManyStore is a [Store] that reads and writes several keys at once, as
// Redis does in one round trip. [Cache.Many] and [Cache.PutMany] use it
// when the store has it, and read and write one key at a time when it
// doesn't.
type ManyStore interface {
	Store
	// GetMany returns the keys' values in the order of keys, with nil for
	// each key that has no value.
	GetMany(ctx context.Context, keys []string) ([][]byte, error)
	// PutMany stores each value for ttl under its key.
	PutMany(ctx context.Context, values map[string][]byte, ttl time.Duration) error
}

// A PruningStore is a [Store] that removes its expired values and locks
// when it's asked to, as [DatabaseStore] does. [Cache.Prune] and the
// cache:prune command use it. A store that expires values on its own, such
// as Redis, doesn't need it.
type PruningStore interface {
	Store
	// Prune removes every value and lock whose lifetime has passed.
	Prune(ctx context.Context) error
}

// A Cache reads and writes JSON values in a [Store], with a prefix in front
// of every key, so applications that share a store don't read each other's
// values. Its methods are safe for concurrent use.
type Cache struct {
	store  Store
	prefix string
	// root is the cache that [Cache.Memo] was called on, or the cache
	// itself, which names the cache's values in a unit of work's [Memos].
	root *Cache
	memo bool
}

// New returns a cache that keeps its values in store, with prefix in front
// of every key and lock name.
func New(store Store, prefix string) *Cache {
	c := &Cache{store: store, prefix: prefix}
	c.root = c

	return c
}

// Memo returns the cache with a memo, which remembers the values it reads
// for the rest of the request, job attempt, command, or test context that
// a call's ctx carries. Reading a key again returns the remembered value
// without asking the store, and a key without a value stays missing:
//
//	settings := cache.Memo(r)
//	theme, ok, err := settings.Get[string](r, "settings:theme") // Reads the store...
//	theme, ok, err = settings.Get[string](r, "settings:theme")  // Returns the remembered value...
//
// Writing or forgetting a key through c, or through any memo of c, forgets
// the remembered value, so a request always reads its own writes, and
// [Cache.Flush] forgets every value. Another process's writes reach the
// next request. Reading through the memo panics when ctx doesn't carry an
// application, as the package's functions do.
func (c *Cache) Memo() *Cache {
	return &Cache{store: c.store, prefix: c.prefix, root: c.root, memo: true}
}

// Store returns the store the cache keeps its values in.
func (c *Cache) Store() Store {
	return c.store
}

// Get returns the key's value as a T. It reports false when the key has no
// value. A value that doesn't decode as a T is an error.
func (c *Cache) Get[T any](ctx context.Context, key string) (T, bool, error) {
	raw, err := c.read(ctx, key)
	if err != nil || raw == nil {
		var zero T
		return zero, false, err
	}
	value, err := decode[T](key, raw)

	return value, err == nil, err
}

// Many returns the values of the keys that have one, as Ts, by key. A key
// without a value isn't in the map:
//
//	names, err := c.Many[string](ctx, "user:1:name", "user:2:name")
//
// A value that doesn't decode as a T is an error.
func (c *Cache) Many[T any](ctx context.Context, keys ...string) (map[string]T, error) {
	raws, err := c.readMany(ctx, keys)
	if err != nil {
		return nil, err
	}

	values := make(map[string]T, len(keys))
	for i, raw := range raws {
		if raw == nil {
			continue
		}
		value, err := decode[T](keys[i], raw)
		if err != nil {
			return nil, err
		}
		values[keys[i]] = value
	}

	return values, nil
}

// PutMany stores each value under its key for ttl. A ttl of zero or less
// removes the keys.
func (c *Cache) PutMany(ctx context.Context, values map[string]any, ttl time.Duration) error {
	if ttl <= 0 {
		for key := range values {
			if err := c.Forget(ctx, key); err != nil {
				return err
			}
		}

		return nil
	}

	raws := make(map[string][]byte, len(values))
	for key, value := range values {
		raw, err := encode(key, value)
		if err != nil {
			return err
		}
		raws[c.prefix+key] = raw
	}
	defer c.forgetMemo(ctx, slices.Collect(maps.Keys(values))...)

	if _, ok := c.store.(ManyStore); ok {
		return c.ops().PutMany(ctx, raws, ttl)
	}
	for key, raw := range raws {
		if err := c.ops().Put(ctx, key, raw, ttl); err != nil {
			return err
		}
	}

	return nil
}

// Pull returns the key's value as a T, as [Cache.Get] does, and removes the
// key.
func (c *Cache) Pull[T any](ctx context.Context, key string) (T, bool, error) {
	value, ok, err := c.Get[T](ctx, key)
	if err != nil || !ok {
		return value, ok, err
	}

	return value, true, c.Forget(ctx, key)
}

// Has reports whether the key has a value.
func (c *Cache) Has(ctx context.Context, key string) (bool, error) {
	raw, err := c.read(ctx, key)

	return raw != nil, err
}

// Put stores the value for ttl. A ttl of zero or less removes the key.
func (c *Cache) Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	if ttl <= 0 {
		return c.Forget(ctx, key)
	}
	raw, err := encode(key, value)
	if err != nil {
		return err
	}
	defer c.forgetMemo(ctx, key)

	return c.ops().Put(ctx, c.prefix+key, raw, ttl)
}

// Add stores the value for ttl only when the key has no value, and reports
// whether it stored it. When several requests race, exactly one of them
// adds the value.
func (c *Cache) Add(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	return c.CompareAndSwap(ctx, key, nil, value, ttl)
}

// CompareAndSwap stores value for ttl only when the key's value is old, or
// when the key has no value and old is nil, and reports whether it stored
// it. Values compare by their JSON.
func (c *Cache) CompareAndSwap(ctx context.Context, key string, old, value any, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, nil
	}
	var oldRaw []byte
	if old != nil {
		var err error
		if oldRaw, err = encode(key, old); err != nil {
			return false, err
		}
	}
	raw, err := encode(key, value)
	if err != nil {
		return false, err
	}
	defer c.forgetMemo(ctx, key)

	return c.ops().CompareAndSwap(ctx, c.prefix+key, oldRaw, raw, ttl)
}

// Touch gives the key's value a new lifetime, ttl from now, without
// changing the value, and reports whether the key had a value. A ttl of
// zero or less removes the key, as with [Cache.Put].
func (c *Cache) Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		had, err := c.Has(ctx, key)
		if err != nil || !had {
			return false, err
		}

		return true, c.Forget(ctx, key)
	}

	defer c.forgetMemo(ctx, key)
	for {
		raw, err := c.ops().Get(ctx, c.prefix+key)
		if err != nil || raw == nil {
			return false, err
		}
		// Swapping the value for itself keeps a value that another caller
		// writes meanwhile, rather than putting the old one back.
		touched, err := c.ops().CompareAndSwap(ctx, c.prefix+key, raw, raw, ttl)
		if err != nil || touched {
			return touched, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
}

// Increment adds by to the key's integer value, keeping its lifetime, and
// returns the new value. Pass a negative by to subtract. It reports false,
// and changes nothing, when the key has no value.
func (c *Cache) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	defer c.forgetMemo(ctx, key)

	return c.ops().Increment(ctx, c.prefix+key, by)
}

// IncrementOrAdd adds by to the key's integer value, or stores by for ttl
// when the key has no value, and returns the new value. A ttl of zero or
// less stores nothing, as with [Cache.Put].
func (c *Cache) IncrementOrAdd(ctx context.Context, key string, by int64, ttl time.Duration) (int64, error) {
	for {
		total, ok, err := c.Increment(ctx, key, by)
		if err != nil || ok {
			return total, err
		}
		added, err := c.Add(ctx, key, by, ttl)
		if err != nil || added || ttl <= 0 {
			return by, err
		}
		// Another caller added the key between the two steps, so it has a
		// value to increment now.
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
}

// Remember returns the key's value, or calls fn, stores what it returns for
// ttl, and returns that. When fn fails, Remember returns its error and
// stores nothing. A stored value that doesn't decode as a T counts as
// missing, so a deploy that changes a cached type keeps working.
//
// When several requests miss at once, each of them calls fn. When the work
// must happen once, take a [Cache.Lock].
func (c *Cache) Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	if value, ok, err := c.decoded[T](ctx, key); err != nil || ok {
		return value, err
	}

	value, err := fn(ctx)
	if err != nil {
		return value, err
	}

	return value, c.Put(ctx, key, value, ttl)
}

// Flexible returns the key's value, as [Cache.Remember] does, but keeps a
// slow value fresh without making a request wait for it. For fresh after
// fn computes the value, Flexible returns it as it is. After that, until
// stale has passed, Flexible returns it at once and calls fn in a new
// goroutine to replace it. Once stale has passed, the value is gone, and
// Flexible calls fn and waits for it.
//
// The goroutine's context has ctx's values but not its cancellation or its
// transaction, so the refresh finishes after the response is sent. Of several callers
// that find the value stale, one refreshes it. A refresh that fails keeps
// the stale value, and logs its error with [slog.Default], which
// laravel.Run sets to the application's logger.
func (c *Cache) Flexible[T any](ctx context.Context, key string, fresh, stale time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	created, found, err := c.Get[int64](ctx, flexibleCreated(key))
	if err != nil {
		var zero T
		return zero, err
	}

	if found {
		value, ok, err := c.decoded[T](ctx, key)
		if err != nil {
			return value, err
		}
		if ok {
			if scope.Now(ctx).Before(time.UnixMilli(created).Add(fresh)) {
				return value, nil
			}

			// The refresh reads past the memo, which may still remember
			// the creation time another caller's refresh replaced.
			go c.root.refreshFlexible(db.Outside(context.WithoutCancel(ctx)), key, created, stale, fn)

			return value, nil
		}
	}

	value, err := fn(ctx)
	if err != nil {
		return value, err
	}

	return value, c.putFlexible(ctx, key, value, stale)
}

// refreshFlexible replaces a stale value, unless another caller is
// replacing it or already has.
func (c *Cache) refreshFlexible[T any](ctx context.Context, key string, created int64, stale time.Duration, fn func(ctx context.Context) (T, error)) {
	lock := c.Lock("laravel:flexible:lock:"+key, max(stale, time.Second))
	err := func() error {
		acquired, err := lock.Acquire(ctx)
		if err != nil || !acquired {
			return err
		}
		defer lock.Release(ctx)

		current, _, err := c.Get[int64](ctx, flexibleCreated(key))
		if err != nil || current != created {
			return err
		}
		value, err := fn(ctx)
		if err != nil {
			return err
		}

		return c.putFlexible(ctx, key, value, stale)
	}()
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("refreshing the cache key %s failed: %v", key, err))
	}
}

// putFlexible stores a value that [Cache.Flexible] computed, with when it
// computed it.
func (c *Cache) putFlexible(ctx context.Context, key string, value any, stale time.Duration) error {
	if err := c.Put(ctx, key, value, stale); err != nil {
		return err
	}

	return c.Put(ctx, flexibleCreated(key), scope.Now(ctx).UnixMilli(), stale)
}

// flexibleCreated returns the key that holds when [Cache.Flexible] computed
// the key's value, in Unix milliseconds.
func flexibleCreated(key string) string {
	return "laravel:flexible:created:" + key
}

// Forget removes the key.
func (c *Cache) Forget(ctx context.Context, key string) error {
	defer c.forgetMemo(ctx, key)

	return c.ops().Forget(ctx, c.prefix+key)
}

// Flush removes every value in the store, whatever its prefix.
func (c *Cache) Flush(ctx context.Context) error {
	defer c.forgetMemos(ctx)

	return c.ops().Flush(ctx)
}

// Prune removes the store's expired values and locks now, when the store
// is a [PruningStore], and reports whether it is. The database store also
// prunes on its own about once an hour, and other stores expire values as
// they go, so Prune is for when you want the rows gone at once, as
// cache:prune does.
func (c *Cache) Prune(ctx context.Context) (bool, error) {
	pruning, ok := c.store.(PruningStore)
	if !ok {
		return false, nil
	}

	return true, pruning.Prune(ctx)
}

// decoded returns the key's value as a T, and reports false when the key
// has no value or its value doesn't decode as a T, which [Cache.Remember]
// and [Cache.Flexible] treat as missing.
func (c *Cache) decoded[T any](ctx context.Context, key string) (T, bool, error) {
	raw, err := c.read(ctx, key)
	if err != nil || raw == nil {
		var zero T
		return zero, false, err
	}
	value, err := decode[T](key, raw)

	return value, err == nil, nil
}

func decode[T any](key string, raw []byte) (T, error) {
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, fmt.Errorf("cache: the value of %s isn't a %T: %w", key, value, err)
	}

	return value, nil
}

func encode(key string, value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("cache: encoding the value of %s: %w", key, err)
	}

	return raw, nil
}

// ErrNotInteger is the error of incrementing a key whose value isn't an
// integer.
var ErrNotInteger = errors.New("cache: the value isn't an integer")

// incremented returns value, an encoded integer, plus by.
func incremented(value []byte, by int64) ([]byte, int64, error) {
	n, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil {
		return nil, 0, ErrNotInteger
	}
	n += by

	return strconv.AppendInt(nil, n, 10), n, nil
}
