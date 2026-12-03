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
	hook  atomic.Pointer[func(context.Context) error]
}

var errDown = errors.New("connection refused")

func (f *flaky) check(ctx context.Context) error {
	f.calls.Add(1)
	if hook := f.hook.Load(); hook != nil {
		if err := (*hook)(ctx); err != nil {
			return err
		}
	}
	if f.down.Load() {
		return errDown
	}
	return nil
}

func (f *flaky) Get(ctx context.Context, key string) ([]byte, error) {
	if err := f.check(ctx); err != nil {
		return nil, err
	}
	return f.Store.Get(ctx, key)
}

func (f *flaky) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := f.check(ctx); err != nil {
		return err
	}
	return f.Store.Put(ctx, key, value, ttl)
}

func (f *flaky) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	if err := f.check(ctx); err != nil {
		return 0, false, err
	}
	return f.Store.Increment(ctx, key, by)
}

func (f *flaky) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if err := f.check(ctx); err != nil {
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

func TestTheFailoverStoreReturnsImmediatelyForPreCanceledContexts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		primary := &flaky{Store: cache.NewMemoryStore()}
		backup := &flaky{Store: cache.NewMemoryStore()}
		c := cache.New(cache.NewFailoverStore(primary, backup), "app_")

		canceled, cancel := context.WithCancel(ctx)
		cancel()

		if err := c.Put(canceled, "theme", "dark", time.Hour); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put with a canceled context returned %v, want context.Canceled", err)
		}
		if primary.calls.Load() != 0 || backup.calls.Load() != 0 {
			t.Fatalf("stores were called %d and %d times for a pre-canceled context, want 0", primary.calls.Load(), backup.calls.Load())
		}

		primary.down.Store(true)
		if err := c.Put(ctx, "theme", "dark", time.Hour); err != nil {
			t.Fatalf("Put during outage returned %v, want backup to take it", err)
		}

		primary.down.Store(false)
		time.Sleep(11 * time.Second)

		if err := c.Put(canceled, "theme", "light", time.Hour); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put after cooldown with a canceled context returned %v, want context.Canceled", err)
		}
		if n := primary.calls.Load(); n != 1 {
			t.Fatalf("primary was tried %d times after a pre-canceled context, want 1", n)
		}

		if err := c.Put(ctx, "theme", "light", time.Hour); err != nil {
			t.Fatalf("live Put after pre-canceled call returned %v, want nil", err)
		}
		if value, _ := primary.Store.Get(ctx, "app_theme"); string(value) != `"light"` {
			t.Errorf("recovered primary holds %q, want \"light\"", value)
		}
	})
}

func TestTheFailoverStoreDoesNotExtendCooldownForCanceledProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var logged bytes.Buffer
		defer slog.SetDefault(slog.Default())
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))

		primary := &flaky{Store: cache.NewMemoryStore()}
		backup := &flaky{Store: cache.NewMemoryStore()}
		c := cache.New(cache.NewFailoverStore(primary, backup), "app_")

		primary.down.Store(true)
		if err := c.Put(ctx, "theme", "dark", time.Hour); err != nil {
			t.Fatalf("Put during outage returned %v, want backup to take it", err)
		}
		backupCalls := backup.calls.Load()

		primary.down.Store(false)
		time.Sleep(11 * time.Second)

		entered := make(chan struct{})
		hook := func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		primary.hook.Store(&hook)

		probeCtx, cancelProbe := context.WithCancel(ctx)
		probeErr := make(chan error, 1)
		go func() {
			probeErr <- c.Put(probeCtx, "theme", "canceled", time.Hour)
		}()

		<-entered
		cancelProbe()
		if err := <-probeErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled probe returned %v, want context.Canceled", err)
		}
		if backup.calls.Load() != backupCalls {
			t.Errorf("canceled probe fell over to backup (%d -> %d calls)", backupCalls, backup.calls.Load())
		}

		primary.hook.Store(nil)
		if err := c.Put(ctx, "theme", "light", time.Hour); err != nil {
			t.Fatalf("live Put after canceled probe returned %v, want nil", err)
		}
		if value, _ := primary.Store.Get(ctx, "app_theme"); string(value) != `"light"` {
			t.Errorf("recovered primary holds %q, want \"light\"", value)
		}

		// When the primary is still down, a canceled probe restores immediate
		// probing without emitting a duplicate outage warning log.
		logged.Reset()
		primary.down.Store(true)
		if err := c.Put(ctx, "mode", "a", time.Hour); err != nil {
			t.Fatalf("Put during second outage returned %v, want backup to take it", err)
		}
		if n := strings.Count(logged.String(), "connection refused"); n != 1 {
			t.Fatalf("initial outage was logged %d times, want 1", n)
		}

		time.Sleep(11 * time.Second)
		entered2 := make(chan struct{})
		hook2 := func(ctx context.Context) error {
			close(entered2)
			<-ctx.Done()
			return ctx.Err()
		}
		primary.hook.Store(&hook2)

		probeCtx2, cancelProbe2 := context.WithCancel(ctx)
		probeErr2 := make(chan error, 1)
		go func() {
			probeErr2 <- c.Put(probeCtx2, "mode", "canceled", time.Hour)
		}()

		<-entered2
		cancelProbe2()
		if err := <-probeErr2; !errors.Is(err, context.Canceled) {
			t.Fatalf("second canceled probe returned %v, want context.Canceled", err)
		}

		primary.hook.Store(nil)
		beforeLiveProbe := primary.calls.Load()
		if err := c.Put(ctx, "mode", "b", time.Hour); err != nil {
			t.Fatalf("live Put while still down returned %v, want backup to take it", err)
		}
		if primary.calls.Load() != beforeLiveProbe+1 {
			t.Errorf("primary was tried %d times after canceled probe, want %d", primary.calls.Load(), beforeLiveProbe+1)
		}
		if n := strings.Count(logged.String(), "connection refused"); n != 1 {
			t.Errorf("ongoing outage was logged %d times after canceled probe, want 1:\n%s", n, logged.String())
		}

		// The failed live probe starts a fresh cooldown so the next call skips primary.
		if err := c.Put(ctx, "mode", "c", time.Hour); err != nil {
			t.Fatalf("Put inside fresh cooldown returned %v, want backup to take it", err)
		}
		if primary.calls.Load() != beforeLiveProbe+1 {
			t.Errorf("primary was tried again within its fresh cooldown (%d calls, want %d)", primary.calls.Load(), beforeLiveProbe+1)
		}
	})
}

func TestTheFailoverStoreCanceledProbeDoesNotOverwriteConcurrentRecovery(t *testing.T) {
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
			t.Fatalf("Put during outage returned %v, want backup to take it", err)
		}

		primary.down.Store(false)
		time.Sleep(11 * time.Second)

		entered := make(chan struct{})
		release := make(chan struct{})
		hook := func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			<-release
			return ctx.Err()
		}
		primary.hook.Store(&hook)

		probeCtx, cancelProbe := context.WithCancel(ctx)
		probeErr := make(chan error, 1)
		go func() {
			probeErr <- c.Put(probeCtx, "theme", "stale-probe", time.Hour)
		}()

		<-entered
		cancelProbe()

		// While the canceled probe is still unwinding, another cooldown elapses
		// and a concurrent caller recovers the primary store.
		primary.hook.Store(nil)
		time.Sleep(11 * time.Second)
		if err := c.Put(ctx, "theme", "recovered", time.Hour); err != nil {
			t.Fatalf("concurrent recovery Put returned %v, want nil", err)
		}

		close(release)
		if err := <-probeErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("stale canceled probe returned %v, want context.Canceled", err)
		}

		// Primary must remain healthy: a subsequent outage logs a fresh warning.
		logged.Reset()
		primary.down.Store(true)
		if err := c.Put(ctx, "theme", "fallback", time.Hour); err != nil {
			t.Fatalf("Put during new outage returned %v, want backup to take it", err)
		}
		if n := strings.Count(logged.String(), "connection refused"); n != 1 {
			t.Errorf("new outage after concurrent recovery was logged %d times, want 1:\n%s", n, logged.String())
		}
	})
}
