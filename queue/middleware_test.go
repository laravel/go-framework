package queue_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/queue"
)

// handled records which jobs ran, by key, since a job is rebuilt from its
// JSON and can't hold the test's own values.
var handled sync.Map

func ran(key string) bool {
	_, ok := handled.Load(key)

	return ok
}

// overlappingJob runs behind WithoutOverlapping.
type overlappingJob struct{ Key string }

func (j overlappingJob) Handle(context.Context) error {
	handled.Store(j.Key, true)

	return nil
}

func (overlappingJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("")}
}

// skipOverlappingJob is skipped rather than released when it overlaps.
type skipOverlappingJob struct{ overlappingJob }

func (skipOverlappingJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("", queue.DontRelease())}
}

// failedOverlappingJob fails while it holds its lock.
type failedOverlappingJob struct{ overlappingJob }

var errOverlappingJobFailed = errors.New("the overlapping job failed")

func (j failedOverlappingJob) Handle(context.Context) error {
	handled.Store(j.Key, true)

	return errOverlappingJobFailed
}

// panickingOverlappingJob panics while it holds its lock.
type panickingOverlappingJob struct{ overlappingJob }

func (j panickingOverlappingJob) Handle(context.Context) error {
	handled.Store(j.Key, true)

	panic("the overlapping job panicked")
}

// sharedKeyJobOne and sharedKeyJobTwo share one lock.
type sharedKeyJobOne struct{ overlappingJob }

func (sharedKeyJobOne) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("", queue.Shared())}
}

type sharedKeyJobTwo struct{ overlappingJob }

func (sharedKeyJobTwo) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("", queue.Shared())}
}

// delayedOverlappingJob comes back a minute after it overlaps.
type delayedOverlappingJob struct{ overlappingJob }

func (delayedOverlappingJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("", queue.ReleaseAfter(time.Minute))}
}

// overlappingJobWithDisplayName has a name of its own.
type overlappingJobWithDisplayName struct{ overlappingJob }

func (overlappingJobWithDisplayName) JobName() string {
	return `App\Actions\WithoutOverlappingTestAction`
}

// overlapQueue returns a queue of the test jobs, and the cache it keeps its
// locks in.
func overlapQueue(t *testing.T) (*queue.Queue, *cache.Cache) {
	t.Helper()

	c := cache.New(cache.NewMemoryStore(), "")
	q, err := queue.New(queue.Config{
		Default:     "sync",
		Connections: map[string]queue.Connection{"sync": {Driver: queue.SyncDriver}},
		Jobs: []any{
			overlappingJob{}, skipOverlappingJob{}, failedOverlappingJob{}, panickingOverlappingJob{},
			sharedKeyJobOne{}, sharedKeyJobTwo{}, delayedOverlappingJob{}, overlappingJobWithDisplayName{},
		},
		Cache: c,
	})
	if err != nil {
		t.Fatal(err)
	}

	return q, c
}

// takeLock takes the lock with the key, as another worker would, and
// reports whether it was free.
func takeLock(t *testing.T, c *cache.Cache, key string) bool {
	t.Helper()

	ok, err := c.Lock(key, 10*time.Second).Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return ok
}

func TestAJobRunsWhenNothingOverlaps(t *testing.T) {
	q, c := overlapQueue(t)
	job := overlappingJob{Key: t.Name()}

	if got := q.Attempt(t.Context(), job, 1, ""); got.Outcome != queue.Succeeded {
		t.Fatalf("the job %s (%v), want it to succeed", got.Outcome, got.Err)
	}
	if !ran(job.Key) {
		t.Error("the job didn't run")
	}
	if !takeLock(t, c, queue.OverlapKey(job, "")) {
		t.Error("the job kept its lock after it ran")
	}
}

func TestTheLockIsReleasedWhenTheJobFails(t *testing.T) {
	tests := []struct {
		name string
		job  any
		key  string
	}{
		{"an error", failedOverlappingJob{overlappingJob{Key: t.Name() + "/error"}}, t.Name() + "/error"},
		{"a panic", panickingOverlappingJob{overlappingJob{Key: t.Name() + "/panic"}}, t.Name() + "/panic"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			q, c := overlapQueue(t)

			got := q.Attempt(t.Context(), test.job, 1, "")
			if got.Outcome != queue.Failed {
				t.Fatalf("the job %s, want it to fail", got.Outcome)
			}
			if test.name == "an error" && !errors.Is(got.Err, errOverlappingJobFailed) {
				t.Errorf("the job failed with %v, want its own error", got.Err)
			}
			if _, ok := errors.AsType[*queue.PanicError](got.Err); test.name == "a panic" && !ok {
				t.Errorf("the job failed with %v, want its panic", got.Err)
			}
			if !ran(test.key) {
				t.Error("the job didn't run")
			}
			if !takeLock(t, c, queue.OverlapKey(test.job, "")) {
				t.Error("the job kept its lock after it failed")
			}
		})
	}
}

func TestAnOverlappingJobIsReleasedBackToTheQueue(t *testing.T) {
	tests := []struct {
		name  string
		job   any
		key   string
		delay time.Duration
	}{
		{"right away by default", overlappingJob{Key: t.Name() + "/default"}, t.Name() + "/default", 0},
		{"after its ReleaseAfter", delayedOverlappingJob{overlappingJob{Key: t.Name() + "/delayed"}}, t.Name() + "/delayed", time.Minute},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			q, c := overlapQueue(t)
			takeLock(t, c, queue.OverlapKey(test.job, ""))

			got := q.Attempt(t.Context(), test.job, 1, "")
			if got.Outcome != queue.Released || got.Delay != test.delay {
				t.Errorf("the job %s after %s (%v), want it released after %s", got.Outcome, got.Delay, got.Err, test.delay)
			}
			if ran(test.key) {
				t.Error("the job ran while another held its lock")
			}
		})
	}
}

func TestAnOverlappingJobCanBeSkipped(t *testing.T) {
	q, c := overlapQueue(t)
	job := skipOverlappingJob{overlappingJob{Key: t.Name()}}
	takeLock(t, c, queue.OverlapKey(job, ""))

	if got := q.Attempt(t.Context(), job, 1, ""); got.Outcome != queue.Succeeded {
		t.Errorf("the job %s (%v), want it removed from the queue without a release", got.Outcome, got.Err)
	}
	if ran(job.Key) {
		t.Error("the job ran while another held its lock")
	}
}

func TestDifferentJobsCanShareOneKey(t *testing.T) {
	q, c := overlapQueue(t)
	takeLock(t, c, queue.OverlapKey(sharedKeyJobTwo{}, "", queue.Shared()))
	job := sharedKeyJobOne{overlappingJob{Key: t.Name()}}

	if got := q.Attempt(t.Context(), job, 1, ""); got.Outcome != queue.Released {
		t.Errorf("the job %s (%v), want it released", got.Outcome, got.Err)
	}
	if ran(job.Key) {
		t.Error("the job ran while another job held the shared lock")
	}
}

func TestTheLockKeyIncludesTheJobName(t *testing.T) {
	job := overlappingJob{}
	tests := []struct {
		name    string
		options []queue.OverlapOption
		want    string
	}{
		{"the job's name", nil, "laravel-queue-overlap:go.laravel.com/queue_test.overlappingJob:key"},
		{"shared", []queue.OverlapOption{queue.Shared()}, "laravel-queue-overlap:key"},
		{"a prefix", []queue.OverlapOption{queue.OverlapPrefix("prefix:")}, "prefix:go.laravel.com/queue_test.overlappingJob:key"},
		{"a prefix, shared", []queue.OverlapOption{queue.OverlapPrefix("prefix:"), queue.Shared()}, "prefix:key"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := queue.OverlapKey(job, "key", test.options...); got != test.want {
				t.Errorf("OverlapKey = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTheLockKeyUsesTheJobsCustomName(t *testing.T) {
	job := overlappingJobWithDisplayName{}
	tests := []struct {
		name    string
		key     string
		options []queue.OverlapOption
		want    string
	}{
		{"the job's name", "key", nil, `laravel-queue-overlap:App\Actions\WithoutOverlappingTestAction:key`},
		{"shared", "key", []queue.OverlapOption{queue.Shared()}, "laravel-queue-overlap:key"},
		{"a prefix", "key", []queue.OverlapOption{queue.OverlapPrefix("prefix:")}, `prefix:App\Actions\WithoutOverlappingTestAction:key`},
		{"a prefix, shared", "key", []queue.OverlapOption{queue.OverlapPrefix("prefix:"), queue.Shared()}, "prefix:key"},
		{"another key", "unit", []queue.OverlapOption{queue.OverlapPrefix("prefix:")}, `prefix:App\Actions\WithoutOverlappingTestAction:unit`},
		{"another key, shared", "unit", []queue.OverlapOption{queue.OverlapPrefix("prefix:"), queue.Shared()}, "prefix:unit"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := queue.OverlapKey(job, test.key, test.options...); got != test.want {
				t.Errorf("OverlapKey = %q, want %q", got, test.want)
			}
		})
	}
}

// heldJob reports whether its lock was held while it ran, in the cache that
// heldCache points to.
type heldJob struct{ Key string }

var heldCache struct {
	sync.Mutex
	c *cache.Cache
}

func (heldJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.WithoutOverlapping("held", queue.ExpireAfter(time.Minute))}
}

func (j heldJob) Handle(ctx context.Context) error {
	heldCache.Lock()
	defer heldCache.Unlock()
	locked, err := heldCache.c.RestoreLock(queue.OverlapKey(j, "held"), "").IsLocked(ctx)
	handled.Store(j.Key, locked)

	return err
}

func TestTheLockIsHeldWhileTheJobRuns(t *testing.T) {
	c := cache.New(cache.NewMemoryStore(), "")
	q, err := queue.New(queue.Config{
		Default:     "sync",
		Connections: map[string]queue.Connection{"sync": {Driver: queue.SyncDriver}},
		Jobs:        []any{heldJob{}},
		Cache:       c,
	})
	if err != nil {
		t.Fatal(err)
	}
	heldCache.Lock()
	heldCache.c = c
	heldCache.Unlock()
	job := heldJob{Key: t.Name()}

	if got := q.Attempt(t.Context(), job, 1, ""); got.Outcome != queue.Succeeded {
		t.Fatalf("the job %s (%v), want it to succeed", got.Outcome, got.Err)
	}
	if locked, _ := handled.Load(job.Key); locked != true {
		t.Error("the job ran without holding its lock")
	}
	if !takeLock(t, c, queue.OverlapKey(job, "held")) {
		t.Error("the job kept its lock after it ran")
	}
}
