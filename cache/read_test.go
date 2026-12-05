package cache_test

import (
	"context"
	"errors"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
)

type interruptedReadStore struct {
	cache.Store
	reads int
	err   error
}

func (s *interruptedReadStore) Get(ctx context.Context, key string) ([]byte, error) {
	s.reads++
	if s.reads == 1 {
		return []byte(`999`), s.err
	}
	return s.Store.Get(ctx, key)
}

func TestAMemoDoesNotRememberStoreErrors(t *testing.T) {
	failure := errors.New("read interrupted")
	store := &interruptedReadStore{Store: cache.NewMemoryStore(), err: failure}
	client, _ := memoApp(t, store, laravel.Routes{})
	ctx := client.Context()
	if err := cache.Put(ctx, "answer", 42, time.Hour); err != nil {
		t.Fatal(err)
	}
	memo := cache.Memo()
	if got, hit, err := memo.Get[int](ctx, "answer"); got != 0 || hit || !errors.Is(err, failure) {
		t.Fatalf("failed read returned %d, %t, %v", got, hit, err)
	}
	for range 2 {
		if got, hit, err := memo.Get[int](ctx, "answer"); got != 42 || !hit || err != nil {
			t.Fatalf("retried read returned %d, %t, %v", got, hit, err)
		}
	}
	if store.reads != 2 {
		t.Fatalf("read the store %d times, want one failure and one successful read", store.reads)
	}
}
