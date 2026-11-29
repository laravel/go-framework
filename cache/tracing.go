package cache

import (
	"context"
	"log/slog"
	"path"
	"reflect"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
)

// traced runs a cache's operations on its store, each in a span of the
// context's span, and logs each key it reads, writes, or removes at the
// debug level, without the key's prefix or its value.
type traced struct {
	store  Store
	prefix string
}

// ops returns the cache's store, with its operations traced and logged.
func (c *Cache) ops() traced {
	return traced{c.store, c.prefix}
}

// Get reads key. When check is set, a value that it refuses fails the
// read's span with check's error, such as a value that doesn't decode.
func (t traced) Get(ctx context.Context, key string, check func(key string, raw []byte) error) ([]byte, error) {
	ctx, span := t.start(ctx, "cache.get", key)
	value, err := t.store.Get(ctx, key)
	if err != nil {
		t.end(span, err)
		return value, err
	}
	t.log(ctx, read(value), key)
	if span != nil {
		span.SetAttributes(attribute.Bool("cache.hit", value != nil))
		t.end(span, t.check(check, key, value))
	}

	return value, nil
}

func (t traced) GetMany(ctx context.Context, keys []string, check func(key string, raw []byte) error) ([][]byte, error) {
	ctx, span := t.start(ctx, "cache.get", "")
	values, err := t.store.(ManyStore).GetMany(ctx, keys)
	failed := err
	if err == nil {
		for i, key := range keys {
			t.log(ctx, read(values[i]), key)
			if span != nil && failed == nil {
				failed = t.check(check, key, values[i])
			}
		}
	}
	t.end(span, failed)

	return values, err
}

// check runs check on a value that a traced read found, with the key
// without its prefix. Only a traced read decodes the value an extra time.
func (t traced) check(check func(key string, raw []byte) error, key string, raw []byte) error {
	if check == nil || raw == nil {
		return nil
	}

	return check(strings.TrimPrefix(key, t.prefix), raw)
}

func (t traced) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	ctx, span := t.start(ctx, "cache.put", key)
	err := t.store.Put(ctx, key, value, ttl)
	if err == nil {
		t.log(ctx, "cache written", key)
	}
	t.end(span, err)

	return err
}

func (t traced) PutMany(ctx context.Context, values map[string][]byte, ttl time.Duration) error {
	ctx, span := t.start(ctx, "cache.put", "")
	err := t.store.(ManyStore).PutMany(ctx, values, ttl)
	if err == nil {
		for key := range values {
			t.log(ctx, "cache written", key)
		}
	}
	t.end(span, err)

	return err
}

func (t traced) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	ctx, span := t.start(ctx, "cache.put", key)
	swapped, err := t.store.CompareAndSwap(ctx, key, old, value, ttl)
	if swapped {
		t.log(ctx, "cache written", key)
	}
	t.end(span, err)

	return swapped, err
}

func (t traced) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	ctx, span := t.start(ctx, "cache.increment", key)
	n, ok, err := t.store.Increment(ctx, key, by)
	if ok {
		t.log(ctx, "cache written", key)
	}
	t.end(span, err)

	return n, ok, err
}

func (t traced) Forget(ctx context.Context, key string) error {
	ctx, span := t.start(ctx, "cache.remove", key)
	err := t.store.Forget(ctx, key)
	if err == nil {
		t.log(ctx, "cache forgotten", key)
	}
	t.end(span, err)

	return err
}

func (t traced) Flush(ctx context.Context) error {
	ctx, span := t.start(ctx, "cache.flush", "")
	err := t.store.Flush(ctx)
	if err == nil {
		t.log(ctx, "cache flushed", "")
	}
	t.end(span, err)

	return err
}

// read returns the log message of a read that found value.
func read(value []byte) string {
	if value == nil {
		return "cache missed"
	}

	return "cache hit"
}

// log logs message for the key, without its prefix, on the logger of the
// application that ctx carries.
func (t traced) log(ctx context.Context, message, key string) {
	logger := scope.Logger(ctx)
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	attrs := []any{"store", storeName(t.store)}
	if key != "" {
		attrs = append(attrs, "key", strings.TrimPrefix(key, t.prefix))
	}
	logger.DebugContext(ctx, message, attrs...)
}

// start starts an operation's span, or returns a nil span when ctx has no
// span to be its parent.
func (t traced) start(ctx context.Context, operation, key string) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, nil
	}
	attrs := []attribute.KeyValue{attribute.String("cache.store", storeName(t.store))}
	if key != "" {
		attrs = append(attrs, attribute.String("cache.key", strings.TrimPrefix(key, t.prefix)))
	}

	return tracer.Start(ctx, operation, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

func (t traced) end(span trace.Span, err error) {
	if span != nil {
		telemetry.End(span, err)
	}
}

// storeName names a store for its spans: memory, database, failover, or
// discard for this package's stores, and the package's name for another's,
// such as redis.
func storeName(store Store) string {
	switch store.(type) {
	case *MemoryStore:
		return "memory"
	case *DatabaseStore:
		return "database"
	case *FailoverStore:
		return "failover"
	case DiscardStore, *DiscardStore:
		return "discard"
	}
	typ := reflect.TypeOf(store)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	return path.Base(typ.PkgPath())
}
