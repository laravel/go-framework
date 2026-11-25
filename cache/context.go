package cache

import (
	"context"
	"time"

	"go.laravel.com/internal/scope"
)

// application is what package cache reads from the application that a
// context carries.
type application interface {
	Cache() *Cache
}

// from returns the cache of the application that ctx carries. function
// names the exported function that needed it, for the panic.
func from(ctx context.Context, function string) *Cache {
	return scope.Get[application](ctx, function).Cache()
}

// Named returns the application's cache in the store called name, such as
// database while CACHE_STORE is redis, or a store a package added. Its
// functions are [Cache]'s methods:
//
//	reports := cache.Named(r, "database")
//	total, err := reports.Remember[int](r, "reports:total", time.Hour, countOrders)
//
// Each store opens once, the first time it's named, and the store that
// CACHE_STORE names is the application's cache itself. Named panics when
// there's no store called name, or when the store can't open, such as the
// database store in an application without a database.
func Named(ctx context.Context, name string) *Cache {
	stores := scope.Get[interface {
		NamedCache(name string) (*Cache, error)
	}](ctx, "cache.Named")
	c, err := stores.NamedCache(name)
	if err != nil {
		panic(err.Error())
	}

	return c
}

// Memo returns the application's cache with a memo, which remembers the
// values it reads for the rest of the request, job attempt, command, or
// test context, as [Cache.Memo] does:
//
//	settings := cache.Memo(r)
//	theme, ok, err := settings.Get[string](r, "settings:theme")
//
// To memoize another store, call Memo on it, as in
// cache.Named(r, "database").Memo().
func Memo(ctx context.Context) *Cache {
	return from(ctx, "cache.Memo").Memo()
}

// Get returns the key's value in the application's cache as a T, as
// [Cache.Get] does. It reports false when the key has no value:
//
//	name, ok, err := cache.Get[string](r, "user:42:name")
func Get[T any](ctx context.Context, key string) (T, bool, error) {
	return from(ctx, "cache.Get").Get[T](ctx, key)
}

// Many returns the values of the keys that have one in the application's
// cache, as Ts, as [Cache.Many] does:
//
//	names, err := cache.Many[string](r, "user:1:name", "user:2:name")
func Many[T any](ctx context.Context, keys ...string) (map[string]T, error) {
	return from(ctx, "cache.Many").Many[T](ctx, keys...)
}

// Pull returns the key's value in the application's cache as a T, and
// removes the key, as [Cache.Pull] does.
func Pull[T any](ctx context.Context, key string) (T, bool, error) {
	return from(ctx, "cache.Pull").Pull[T](ctx, key)
}

// Has reports whether the key has a value in the application's cache.
func Has(ctx context.Context, key string) (bool, error) {
	return from(ctx, "cache.Has").Has(ctx, key)
}

// Put stores the value in the application's cache for ttl, as [Cache.Put]
// does:
//
//	err := cache.Put(r, "user:42:name", "Taylor", 10*time.Minute)
func Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	return from(ctx, "cache.Put").Put(ctx, key, value, ttl)
}

// PutMany stores each value under its key in the application's cache for
// ttl, as [Cache.PutMany] does:
//
//	err := cache.PutMany(r, map[string]any{"user:1:name": "Taylor", "user:2:name": "Abigail"}, 10*time.Minute)
func PutMany(ctx context.Context, values map[string]any, ttl time.Duration) error {
	return from(ctx, "cache.PutMany").PutMany(ctx, values, ttl)
}

// Add stores the value in the application's cache for ttl only when the
// key has no value, as [Cache.Add] does.
func Add(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.Add").Add(ctx, key, value, ttl)
}

// CompareAndSwap stores value in the application's cache for ttl only
// when the key's value is old, as [Cache.CompareAndSwap] does.
func CompareAndSwap(ctx context.Context, key string, old, value any, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.CompareAndSwap").CompareAndSwap(ctx, key, old, value, ttl)
}

// Touch gives the key's value in the application's cache a new lifetime,
// as [Cache.Touch] does.
func Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.Touch").Touch(ctx, key, ttl)
}

// Increment adds by to the key's integer value in the application's
// cache, as [Cache.Increment] does.
func Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	return from(ctx, "cache.Increment").Increment(ctx, key, by)
}

// IncrementOrAdd adds by to the key's integer value in the application's
// cache, or stores by for ttl, as [Cache.IncrementOrAdd] does. This counts
// a client's requests in the minute since its first one:
//
//	hits, err := cache.IncrementOrAdd(r, "hits:"+r.IP(), 1, time.Minute)
func IncrementOrAdd(ctx context.Context, key string, by int64, ttl time.Duration) (int64, error) {
	return from(ctx, "cache.IncrementOrAdd").IncrementOrAdd(ctx, key, by, ttl)
}

// Remember returns the key's value in the application's cache, or calls fn
// and stores what it returns for ttl, as [Cache.Remember] does:
//
//	titles, err := cache.Remember(r, "posts:titles", time.Hour, func(ctx context.Context) ([]string, error) {
//		return db.Table("posts").WhereNotNull("published_at").Pluck[string](ctx, "title")
//	})
func Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return from(ctx, "cache.Remember").Remember(ctx, key, ttl, fn)
}

// Flexible returns the key's value in the application's cache, and
// refreshes it in the background once it's older than fresh, as
// [Cache.Flexible] does:
//
//	posts, err := cache.Flexible(r, "posts:count", 5*time.Minute, 10*time.Minute, func(ctx context.Context) (int, error) {
//		return db.Table("posts").Count(ctx)
//	})
func Flexible[T any](ctx context.Context, key string, fresh, stale time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return from(ctx, "cache.Flexible").Flexible(ctx, key, fresh, stale, fn)
}

// Forget removes the key from the application's cache.
func Forget(ctx context.Context, key string) error {
	return from(ctx, "cache.Forget").Forget(ctx, key)
}

// Flush removes every value in the application's cache store, whatever
// its prefix.
func Flush(ctx context.Context) error {
	return from(ctx, "cache.Flush").Flush(ctx)
}

// Lock returns the named lock in the application's cache, which is held
// for ttl once it's taken, as [Cache.Lock] does:
//
//	lock := cache.Lock(r, "reports", 10*time.Second)
//	ok, err := lock.Acquire(r)
//	if err != nil {
//		return web.Fail(err)
//	}
//	if ok {
//		defer lock.Release(r)
//		// ...
//	}
func Lock(ctx context.Context, name string, ttl time.Duration) *AtomicLock {
	return from(ctx, "cache.Lock").Lock(name, ttl)
}

// RestoreLock returns the named lock in the application's cache as owner
// holds it, as [Cache.RestoreLock] does.
func RestoreLock(ctx context.Context, name, owner string) *AtomicLock {
	return from(ctx, "cache.RestoreLock").RestoreLock(name, owner)
}
