package cache_test

import (
	"log/slog"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/internal/scope"
)

func BenchmarkCacheSingleRead(b *testing.B) {
	for _, test := range []struct {
		name string
		memo bool
		hit  bool
	}{
		{"MemoryHit", false, true},
		{"MemoryMiss", false, false},
		{"MemoHit", true, true},
		{"MemoMiss", true, false},
	} {
		b.Run(test.name, func(b *testing.B) {
			c := cache.New(cache.NewMemoryStore(), "app_")
			ctx := scope.With(b.Context(), cacheScope{cache: c, memos: &cache.Memos{}, logger: slog.New(slog.DiscardHandler)})
			if test.hit {
				if err := c.Put(ctx, "answer", 42, time.Hour); err != nil {
					b.Fatal(err)
				}
			}
			if test.memo {
				c = c.Memo()
			}
			want := 0
			if test.hit {
				want = 42
			}
			if got, hit, err := c.Get[int](ctx, "answer"); got != want || hit != test.hit || err != nil {
				b.Fatalf("warmup: got %d, %t, %v", got, hit, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got, hit, err := c.Get[int](ctx, "answer"); got != want || hit != test.hit || err != nil {
					b.Fatalf("got %d, %t, %v", got, hit, err)
				}
			}
		})
	}
}

func BenchmarkCacheManyRead(b *testing.B) {
	c := cache.New(cache.NewMemoryStore(), "app_")
	ctx := scope.With(b.Context(), cacheScope{cache: c, logger: slog.New(slog.DiscardHandler)})
	if err := c.Put(ctx, "answer", 42, time.Hour); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := c.Many[int](ctx, "answer", "missing")
		if err != nil || len(got) != 1 || got["answer"] != 42 {
			b.Fatalf("got %v, %v", got, err)
		}
	}
}
