package laravel_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/task"
	"go.laravel.com/web"
)

func TestOnceRunsOncePerRequest(t *testing.T) {
	var calls atomic.Int64
	count := laravel.Once(func(ctx context.Context) (int64, error) {
		return calls.Add(1), nil
	})
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
		route.Get("/count", func(r *web.Request) *web.Response {
			first, _ := count(r)
			second, _ := count(r)
			var background int64
			done := make(chan struct{})
			r.Background(func(ctx context.Context) error {
				defer close(done)
				background, _ = count(ctx)

				return nil
			})
			<-done

			return web.Text(fmt.Sprint(first, second, background))
		})
	}}})

	client.Get("/api/count").AssertOK().AssertSee("1 1 1")
	client.Get("/api/count").AssertOK().AssertSee("2 2 2")
}

func TestOnceCallsAtTheSameTimeShareTheFirst(t *testing.T) {
	var calls atomic.Int64
	release := make(chan struct{})
	slow := laravel.Once(func(ctx context.Context) (int64, error) {
		<-release

		return calls.Add(1), nil
	})
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	var wg sync.WaitGroup
	results := make([]int64, 8)
	for i := range results {
		wg.Go(func() { results[i], _ = slow(ctx) })
	}
	close(release)
	wg.Wait()

	for _, result := range results {
		if result != 1 {
			t.Fatalf("the calls returned %v, want every call to share the first's value", results)
		}
	}
}

func TestOnceForRemembersEachKey(t *testing.T) {
	var calls atomic.Int64
	find := laravel.OnceFor(func(ctx context.Context, id int64) (string, error) {
		calls.Add(1)

		return fmt.Sprintf("user %d", id), nil
	})
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	first, _ := find(ctx, 1)
	again, _ := find(ctx, 1)
	other, _ := find(ctx, 2)
	if first != "user 1" || again != "user 1" || other != "user 2" || calls.Load() != 2 {
		t.Errorf("OnceFor returned %q, %q, %q after %d calls, want one call per key", first, again, other, calls.Load())
	}
}

func TestOnceForgetsACallThatPanicked(t *testing.T) {
	var calls atomic.Int64
	flaky := laravel.Once(func(ctx context.Context) (int64, error) {
		if calls.Add(1) == 1 {
			panic("the first call fails")
		}

		return calls.Load(), nil
	})
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	func() {
		defer func() { _ = recover() }()
		_, _ = flaky(ctx)
	}()
	if value, err := flaky(ctx); err != nil || value != 2 {
		t.Errorf("Once returned %d, %v after a panic, want the next call to run again", value, err)
	}
}

func TestOnceThatCallsItselfPanicsRatherThanWaitingForever(t *testing.T) {
	var factorial func(ctx context.Context, n int) (int, error)
	factorial = laravel.OnceFor(func(ctx context.Context, n int) (int, error) {
		if n <= 1 {
			return 1, nil
		}
		smaller, err := factorial(ctx, n-1)
		return n * smaller, err
	})
	var loop func(ctx context.Context, n int) (int, error)
	loop = laravel.OnceFor(func(ctx context.Context, n int) (int, error) {
		var looped int
		err := task.Run(ctx, func(ctx context.Context) (err error) {
			looped, err = loop(ctx, n)
			return err
		})
		return looped, err
	})
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	if value, err := factorial(ctx, 5); value != 120 || err != nil {
		t.Errorf("factorial returned %d, %v, want 120: different keys aren't a cycle", value, err)
	}

	// task.Run returns its goroutine's panic as an error.
	failed := make(chan error, 1)
	go func() {
		_, err := loop(ctx, 1)
		failed <- err
	}()
	select {
	case err := <-failed:
		if err == nil || !strings.Contains(err.Error(), "laravel.OnceFor") || !strings.Contains(err.Error(), "calls itself") {
			t.Errorf("a value that needs itself returned %v, want the panic that names laravel.OnceFor and the cycle", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a value that needs itself waited forever")
	}
}

func TestOnceValuesThatNeedEachOtherAtTheSameTimePanicRatherThanWaitingForever(t *testing.T) {
	aStarted, bStarted := make(chan struct{}), make(chan struct{})
	startA, startB := sync.OnceFunc(func() { close(aStarted) }), sync.OnceFunc(func() { close(bStarted) })
	var a, b func(ctx context.Context) (int, error)
	a = laravel.Once(func(ctx context.Context) (int, error) {
		startA()
		<-bStarted
		value, err := b(ctx)
		return value + 1, err
	})
	b = laravel.Once(func(ctx context.Context) (int, error) {
		startB()
		<-aStarted
		value, err := a(ctx)
		return value + 1, err
	})
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	failed := make(chan error, 2)
	for _, value := range []func(ctx context.Context) (int, error){a, b} {
		go func() {
			failed <- task.Run(ctx, func(ctx context.Context) error {
				_, err := value(ctx)
				return err
			})
		}()
	}
	for range 2 {
		select {
		case err := <-failed:
			if err == nil || !strings.Contains(err.Error(), "laravel.Once") {
				t.Errorf("a value that needs one that needs it returned %v, want the panic that names laravel.Once", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("two values that need each other waited forever")
		}
	}
}
