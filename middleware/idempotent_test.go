package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func postWithKey(client *webtest.Client, key string) *webtest.Response {
	req := httptest.NewRequest(http.MethodPost, "/hook", nil)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}

	return client.Do(req)
}

func TestIdempotentReplaysSuccessfulResponseWithoutReexecuting(t *testing.T) {
	var calls atomic.Int32
	client, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{
			TTL: time.Hour,
		}).Post("/hook", func(r *web.Request) *web.Response {
			n := calls.Add(1)

			return web.Created(map[string]any{"attempt": n})
		})
	})

	first := postWithKey(client, "evt-1").AssertStatus(http.StatusCreated)
	if first.Header.Get("X-Idempotent-Replay") != "" {
		t.Errorf("first response unexpectedly marked as replay")
	}

	second := postWithKey(client, "evt-1").AssertStatus(http.StatusCreated).AssertJSON(map[string]any{"attempt": 1})
	if second.Header.Get("X-Idempotent-Replay") != "true" {
		t.Errorf("replay response missing X-Idempotent-Replay header")
	}

	postWithKey(client, "evt-2").AssertStatus(http.StatusCreated).AssertJSON(map[string]any{"attempt": 2})

	if calls.Load() != 2 {
		t.Fatalf("expected 2 handler executions, got %d", calls.Load())
	}
}

func TestIdempotentMissingAndOversizedKeys(t *testing.T) {
	var calls atomic.Int32
	strict, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{}).Post("/hook", func(r *web.Request) *web.Response {
			calls.Add(1)

			return web.Text("ok")
		})
	})

	postWithKey(strict, "").AssertStatus(http.StatusBadRequest)
	postWithKey(strict, string(make([]byte, 513))).AssertStatus(http.StatusBadRequest)
	if calls.Load() != 0 {
		t.Fatalf("expected 0 handler calls, got %d", calls.Load())
	}

	permissive, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{
			AllowMissing: true,
		}).Post("/hook", func(r *web.Request) *web.Response {
			calls.Add(1)

			return web.Text("ok")
		})
	})

	postWithKey(permissive, "").AssertOK()
	postWithKey(permissive, "").AssertOK()
	if calls.Load() != 2 {
		t.Fatalf("expected 2 handler calls with AllowMissing, got %d", calls.Load())
	}
}

func TestIdempotentAllowsSafeRetryAfterFailureAndExpiresAfterTTL(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	client, clock := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{
			TTL: time.Hour,
		}).Post("/hook", func(r *web.Request) *web.Response {
			n := calls.Add(1)
			if n == 1 {
				return web.Fail(errors.New("temporary database outage"))
			}

			return web.JSON(map[string]any{"ok": true, "attempt": n})
		})
	})
	clock.StopAt(now)

	postWithKey(client, "evt-retry").AssertStatus(http.StatusInternalServerError)
	postWithKey(client, "evt-retry").AssertOK().AssertJSON(map[string]any{"ok": true, "attempt": 2})
	postWithKey(client, "evt-retry").AssertOK().AssertJSON(map[string]any{"ok": true, "attempt": 2})

	clock.StopAt(now.Add(2 * time.Hour))
	postWithKey(client, "evt-retry").AssertOK().AssertJSON(map[string]any{"ok": true, "attempt": 3})
}

func TestIdempotentSerializesConcurrentRequests(t *testing.T) {
	t.Run("fail fast with 409 when LockWait is zero", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})

		client, _ := serveWebhook(t, func(route *routing.Router) {
			route.Middleware(middleware.Idempotent{}).Post("/hook", func(r *web.Request) *web.Response {
				calls.Add(1)
				close(started)
				<-release

				return web.Text("done")
			})
		})

		var wg sync.WaitGroup
		wg.Add(1)
		var firstStatus int
		go func() {
			defer wg.Done()
			firstStatus = postWithKey(client, "evt-race").Status
		}()

		<-started
		postWithKey(client, "evt-race").AssertStatus(http.StatusConflict)

		close(release)
		wg.Wait()

		if firstStatus != http.StatusOK {
			t.Fatalf("expected first request 200, got %d", firstStatus)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 execution, got %d", calls.Load())
		}
	})

	t.Run("waits and replays cached response when LockWait is set", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})

		client, _ := serveWebhook(t, func(route *routing.Router) {
			route.Middleware(middleware.Idempotent{
				LockWait: 2 * time.Second,
			}).Post("/hook", func(r *web.Request) *web.Response {
				calls.Add(1)
				close(started)
				<-release

				return web.Text("shared-result")
			})
		})

		const workers = 5
		statuses := make([]int, workers)
		bodies := make([]string, workers)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := postWithKey(client, "evt-wait")
			statuses[0] = res.Status
			bodies[0] = res.Body
		}()

		<-started
		for i := 1; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				res := postWithKey(client, "evt-wait")
				statuses[idx] = res.Status
				bodies[idx] = res.Body
			}(i)
		}

		time.Sleep(30 * time.Millisecond)
		close(release)
		wg.Wait()

		if calls.Load() != 1 {
			t.Fatalf("expected exactly 1 execution across %d concurrent requests, got %d", workers, calls.Load())
		}
		for i := range workers {
			if statuses[i] != http.StatusOK || bodies[i] != "shared-result" {
				t.Errorf("worker %d got (%d, %q), want (200, %q)", i, statuses[i], bodies[i], "shared-result")
			}
		}
	})
}

type failingCacheStore struct{}

func (failingCacheStore) Get(context.Context, string) ([]byte, error) {
	return nil, errors.New("redis connection refused")
}
func (failingCacheStore) Put(context.Context, string, []byte, time.Duration) error {
	return errors.New("redis connection refused")
}
func (failingCacheStore) CompareAndSwap(context.Context, string, []byte, []byte, time.Duration) (bool, error) {
	return false, errors.New("redis connection refused")
}
func (failingCacheStore) Increment(context.Context, string, int64) (int64, bool, error) {
	return 0, false, errors.New("redis connection refused")
}
func (failingCacheStore) Forget(context.Context, string) error {
	return errors.New("redis connection refused")
}
func (failingCacheStore) Flush(context.Context) error {
	return errors.New("redis connection refused")
}
func (failingCacheStore) AcquireLock(context.Context, string, string, time.Duration) (bool, error) {
	return false, errors.New("redis connection refused")
}
func (failingCacheStore) ReleaseLock(context.Context, string, string) (bool, error) {
	return false, errors.New("redis connection refused")
}
func (failingCacheStore) LockOwner(context.Context, string) (string, error) {
	return "", errors.New("redis connection refused")
}

func TestIdempotentHandlesUnavailableCacheStore(t *testing.T) {
	var calls atomic.Int32
	stores := map[string]*cache.Cache{
		"broken": cache.New(failingCacheStore{}, ""),
	}

	closed, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{
			Store: "broken",
		}).Post("/hook", func(r *web.Request) *web.Response {
			calls.Add(1)

			return web.Text("ok")
		})
	}, stores)

	postWithKey(closed, "evt-1").AssertStatus(http.StatusServiceUnavailable)
	if calls.Load() != 0 {
		t.Fatalf("expected 0 calls when FailOpen is false, got %d", calls.Load())
	}

	open, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.Idempotent{
			Store:    "broken",
			FailOpen: true,
		}).Post("/hook", func(r *web.Request) *web.Response {
			calls.Add(1)

			return web.Text("ok")
		})
	}, stores)

	postWithKey(open, "evt-1").AssertOK()
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call when FailOpen is true, got %d", calls.Load())
	}
}
