package cache_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.laravel.com/cache"
)

// flaky is a memory store that fails every call while it's down, and
// counts the calls it gets.
type flaky struct {
	cache.Store
	down  atomic.Bool
	calls atomic.Int64
}

var errDown = errors.New("connection refused")

func (f *flaky) check() error {
	f.calls.Add(1)
	if f.down.Load() {
		return errDown
	}
	return nil
}

func (f *flaky) Get(ctx context.Context, key string) ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	return f.Store.Get(ctx, key)
}

func (f *flaky) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := f.check(); err != nil {
		return err
	}
	return f.Store.Put(ctx, key, value, ttl)
}

func (f *flaky) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	if err := f.check(); err != nil {
		return 0, false, err
	}
	return f.Store.Increment(ctx, key, by)
}

func (f *flaky) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if err := f.check(); err != nil {
		return false, err
	}
	return f.Store.AcquireLock(ctx, name, owner, ttl)
}

func TestTheFailoverStoreMovesOnWhileAStoreIsDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var logged bytes.Buffer
		defer slog.SetDefault(slog.Default())
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))

		primary := &flaky{Store: cache.NewMemoryStore()}
		backup := cache.NewMemoryStore()
		c := cache.New(cache.NewFailoverStore(primary, backup), "app_")

		primary.down.Store(true)
		if err := c.Put(ctx, "theme", "dark", time.Hour); err != nil {
			t.Fatalf("Put returned %v, want the backup to take it", err)
		}
		if got, _, err := c.Get[string](ctx, "theme"); got != "dark" || err != nil {
			t.Errorf("Get returned %q, %v, want dark from the backup", got, err)
		}
		if n := primary.calls.Load(); n != 1 {
			t.Errorf("the down store was tried %d times within its cooldown, want once", n)
		}
		if n := strings.Count(logged.String(), "connection refused"); n != 1 {
			t.Errorf("the outage was logged %d times, want once:\n%s", n, logged.String())
		}

		if ok, err := c.Lock("reports", time.Minute).Acquire(ctx); ok || !errors.Is(err, errDown) {
			t.Errorf("acquiring a lock during the outage returned %v, %v, want the first store's error", ok, err)
		}

		if err := c.Put(ctx, "name", "Taylor", time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Increment(ctx, "name", 1); !errors.Is(err, cache.ErrNotInteger) {
			t.Errorf("incrementing text returned %v, want ErrNotInteger from the backup", err)
		}

		primary.down.Store(false)
		time.Sleep(11 * time.Second)
		if err := c.Put(ctx, "theme", "light", time.Hour); err != nil {
			t.Fatal(err)
		}
		if value, _ := primary.Store.Get(ctx, "app_theme"); string(value) != `"light"` {
			t.Errorf("after its cooldown, the recovered store holds %q, want \"light\"", value)
		}
	})
}

func TestTheFailoverStoreAlwaysTriesItsLastStore(t *testing.T) {
	first, last := &flaky{Store: cache.NewMemoryStore()}, &flaky{Store: cache.NewMemoryStore()}
	first.down.Store(true)
	last.down.Store(true)
	c := cache.New(cache.NewFailoverStore(first, last), "app_")

	for range 2 {
		if err := c.Put(t.Context(), "theme", "dark", time.Hour); !errors.Is(err, errDown) {
			t.Errorf("Put during a full outage returned %v, want the stores' errors", err)
		}
	}
	if n := last.calls.Load(); n != 2 {
		t.Errorf("the last store was tried %d times, want every time", n)
	}
}
