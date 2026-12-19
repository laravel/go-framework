package scope_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"go.laravel.com/internal/scope"
)

type logged struct{ logger *slog.Logger }

func (a logged) Logger() *slog.Logger { return a.logger }

func TestLoggerIsTheApplicationsOrElseTheDefault(t *testing.T) {
	own := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	if got := scope.Logger(scope.With(t.Context(), logged{own})); got != own {
		t.Errorf("Logger returned %p for an application's context, want its logger %p", got, own)
	}
	if got := scope.Logger(context.Background()); got != slog.Default() {
		t.Errorf("Logger returned %p outside an application, want slog.Default()", got)
	}
}

func TestNestedScopeWithResetsOuterFinisher(t *testing.T) {
	outer, outerFinish := scope.WithFinish(scope.With(t.Context(), logged{}))
	defer outerFinish.Close(outer)

	// A new scope.With inside an active finish scope must not inherit the outer Finisher.
	nested := scope.With(outer, logged{})
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected OnFinish on nested unowned scope.With to panic, but it inherited outer Finisher")
		}
	}()
	scope.OnFinish(nested, "test.OnFinish", nested, func(context.Context) error { return nil })
}

func TestFinisherConcurrentRegistration(t *testing.T) {
	ctx, finish := scope.WithFinish(scope.With(t.Context(), logged{}))
	var mu sync.Mutex
	var count int

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			scope.OnFinish(ctx, "test.OnFinish", ctx, func(context.Context) error {
				mu.Lock()
				count++
				mu.Unlock()
				return nil
			})
			scope.OnFinishFor(ctx, "test.OnFinishFor", i%4, ctx, func(context.Context) error {
				mu.Lock()
				count++
				mu.Unlock()
				return nil
			})
		})
	}
	wg.Wait()
	finish.Close(ctx)

	if count != 20 {
		t.Errorf("ran %d callbacks, want 20 (16 unkeyed + 4 deduplicated keys)", count)
	}
}

func TestAHeldFinisherRunsItsCallbacksOnceTheLastHoldEnds(t *testing.T) {
	var ran []string
	after := func(name string) func() { return func() { ran = append(ran, name) } }
	register := func(ctx context.Context, name string) {
		scope.OnFinish(ctx, "test.OnFinish", ctx, func(context.Context) error {
			ran = append(ran, name)
			return nil
		})
	}

	// Two handlers past their deadlines, one inside the other.
	ctx, finish := scope.WithFinish(scope.With(t.Context(), logged{}))
	finish.Hold()
	finish.Hold()
	finish.Close(ctx)
	register(ctx, "first")
	finish.Drain(ctx)
	finish.Release(ctx, after("after outer"))
	register(ctx, "second")
	finish.Close(ctx)
	if len(ran) != 0 {
		t.Fatalf("ran %v while held, want nothing", ran)
	}
	finish.Release(ctx, after("after inner"))
	finish.Close(ctx)
	if want := []string{"first", "second", "after outer", "after inner"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v once the last hold ended, want %v", ran, want)
	}

	// A hold that ends before Close leaves the callbacks to Close.
	ran = nil
	other, otherFinish := scope.WithFinish(scope.With(t.Context(), logged{}))
	register(other, "early")
	otherFinish.Hold()
	otherFinish.Release(other, after("after"))
	if want := []string{"after"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %v before Close, want %v", ran, want)
	}
	otherFinish.Close(other)
	if want := []string{"after", "early"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v on Close, want %v", ran, want)
	}

	defer func() {
		if recover() == nil {
			t.Error("OnFinish after the last hold ended didn't panic")
		}
	}()
	register(ctx, "late")
}
