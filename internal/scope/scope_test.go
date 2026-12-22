package scope_test

import (
	"bytes"
	"context"
	"log/slog"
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
