package redis_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
)

const dispatchReproQueueEnv = "LARAVEL_TEST_QUEUE_UNIQUE_REPRO"

func sharedRedisQueue(t *testing.T, name string) *laraveltest.Client {
	t.Helper()
	url := os.Getenv("LARAVEL_TEST_REDIS_URL")
	if url == "" {
		t.Skip("LARAVEL_TEST_REDIS_URL isn't set")
	}
	cfg := laraveltest.Config()
	cfg.Redis.Connections["default"] = config.RedisConnection{URL: url, DB: defaultDB}
	cfg.Redis.Connections["cache"] = config.RedisConnection{URL: url, DB: cacheDB}
	cfg.Queue.Default = "redis"
	redisQueue := cfg.Queue.Connections["redis"]
	redisQueue.Queue = name
	cfg.Queue.Connections["redis"] = redisQueue
	cfg.Cache.Store = "redis"
	cfg.Cache.RedisLockConnection = "cache"
	cfg.Cache.Prefix = name + ":cache:"

	return laraveltest.New(t, laravel.Options{Config: cfg, Jobs: []any{noteJob{}}})
}

// This reproduction records the current behavior for laravel/go-framework#366.
// It deliberately expects two jobs; it is not a contract for future unique jobs.
func TestIdenticalDispatchesFromSeparateProcessesReachTheSameRedisQueue(t *testing.T) {
	name := "unique-repro:" + rand.Text()
	client := sharedRedisQueue(t, name)
	q := queue.From(client.Context())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := q.Clear(ctx, "redis", name); err != nil {
			t.Errorf("clear reproduction queue: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperDispatchesIdenticalRedisJob$", "-test.count=1")
			cmd.Env = append(os.Environ(), dispatchReproQueueEnv+"="+name)
			if output, err := cmd.CombinedOutput(); err != nil {
				results <- fmt.Errorf("dispatch helper: %w\n%s", err, output)
				return
			}
			results <- nil
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	sizes, ok, err := q.Sizes(ctx, "redis", name)
	if err != nil || !ok || sizes.Pending != 2 || sizes.Total() != 2 {
		t.Fatalf("Sizes returned %+v, %t, %v; want two pending copies", sizes, ok, err)
	}

	client.Command("queue:work --stop-when-empty").AssertSuccessful()
	if got := noted(name); !slices.Equal(got, []string{"ran", "ran"}) {
		t.Fatalf("worker recorded %q; want both copies to run", got)
	}
}

func TestHelperDispatchesIdenticalRedisJob(t *testing.T) {
	name := os.Getenv(dispatchReproQueueEnv)
	if name == "" {
		t.Skip("run by the cross-process dispatch reproduction")
	}
	client := sharedRedisQueue(t, name)
	if _, err := queue.Dispatch(client.Context(), noteJob{Key: name, Note: "ran"}); err != nil {
		t.Fatal(err)
	}
}
