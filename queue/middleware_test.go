package queue_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/rate"
)

// handled counts how many times each test's jobs ran, by key, since a job is
// rebuilt from its JSON and can't hold the test's own values.
var handled struct {
	sync.Mutex
	m map[string]int
}

func handle(key string) {
	handled.Lock()
	defer handled.Unlock()
	if handled.m == nil {
		handled.m = map[string]int{}
	}
	handled.m[key]++
}

func timesHandled(key string) int {
	handled.Lock()
	defer handled.Unlock()

	return handled.m[key]
}

// testLimit is a queue.RateLimit a job can carry in its JSON, its span in
// milliseconds.
type testLimit struct {
	Max  int
	Span int64
	By   string
}

// rateLimitedJob counts against its Limits under the name "test", like the
// PHP tests' jobs behind new RateLimited('test'). An Admin job has no limits.
type rateLimitedJob struct {
	Key         string
	Limits      []testLimit
	Admin       bool
	DontRelease bool
	// ReleaseAfter is in seconds.
	ReleaseAfter int
}

func (j rateLimitedJob) Middleware() []queue.Middleware {
	var options []queue.MiddlewareOption
	if j.DontRelease {
		options = append(options, queue.DontRelease())
	}
	if j.ReleaseAfter > 0 {
		options = append(options, queue.ReleaseAfter(time.Duration(j.ReleaseAfter)*time.Second))
	}

	return []queue.Middleware{queue.RateLimited("test", func(ctx context.Context) ([]queue.RateLimit, error) {
		if j.Admin {
			return nil, nil
		}
		limits := make([]queue.RateLimit, len(j.Limits))
		for i, l := range j.Limits {
			limits[i] = queue.RateLimit{Limit: rate.Per(l.Max, time.Duration(l.Span)*time.Millisecond), By: l.By}
		}

		return limits, nil
	}, options...)}
}

func (j rateLimitedJob) Handle(ctx context.Context) error {
	handle(j.Key)
	return nil
}

// fixedRateLimitedJob counts against one fixed limit through the
// RateLimitedTo shorthand, its span in milliseconds.
type fixedRateLimitedJob struct {
	Key  string
	Max  int
	Span int64
}

func (j fixedRateLimitedJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.RateLimitedTo("test", rate.Per(j.Max, time.Duration(j.Span)*time.Millisecond))}
}

func (j fixedRateLimitedJob) Handle(ctx context.Context) error {
	handle(j.Key)
	return nil
}

const hour = int64(time.Hour / time.Millisecond)

var perHour = []testLimit{{Max: 1, Span: hour}}

// eachCacheStore runs test against an application whose cache is in memory,
// and again on Redis when LARAVEL_TEST_REDIS_URL is set, since the limits
// live in the cache. The clock starts at 2000-01-01 00:00:00 UTC.
func eachCacheStore(t *testing.T, test func(t *testing.T, client *laraveltest.Client)) {
	t.Helper()

	stores := []string{"memory"}
	if os.Getenv("LARAVEL_TEST_REDIS_URL") != "" {
		stores = append(stores, "redis")
	}
	for _, store := range stores {
		t.Run(store, func(t *testing.T) {
			cfg := laraveltest.Config()
			if store == "redis" {
				cfg.Cache.Store = "redis"
				cfg.Cache.Prefix = "rate-limited-" + strings.ToLower(rand.Text()) + ":"
				cfg.Redis.Connections = map[string]config.RedisConnection{
					"default": {URL: os.Getenv("LARAVEL_TEST_REDIS_URL"), DB: 9},
					"cache":   {URL: os.Getenv("LARAVEL_TEST_REDIS_URL"), DB: 9},
				}
			}
			client := laraveltest.New(t, laravel.Options{Config: cfg, Jobs: []any{rateLimitedJob{}, fixedRateLimitedJob{}}})
			client.TravelTo(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC))

			test(t, client)
		})
	}
}

// assertRan attempts job and checks that it ran.
func assertRan(t *testing.T, client *laraveltest.Client, key string, job any) {
	t.Helper()

	before := timesHandled(key)
	client.Attempt(job).AssertSucceeded()
	if timesHandled(key) != before+1 {
		t.Errorf("the job didn't run, want it to run within its limits")
	}
}

// assertHeldBack checks that an attempt didn't run the job.
func assertHeldBack(t *testing.T, key string, before int) {
	t.Helper()

	if got := timesHandled(key); got != before {
		t.Errorf("the job ran, want it held back by its limits")
	}
}

func TestAJobWithNoLimitsAlwaysRuns(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name()}

		assertRan(t, client, job.Key, job)
		assertRan(t, client, job.Key, job)
	})
}

func TestAJobIsReleasedOnceItsLimitIsReached(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name(), Limits: perHour}

		assertRan(t, client, job.Key, job)
		client.Attempt(job).AssertReleasedAfter(time.Hour)
		assertHeldBack(t, job.Key, 1)

		// The shorthand's limit counts under the same name, so it's
		// already reached too.
		fixed := fixedRateLimitedJob{Key: t.Name() + "-fixed", Max: 1, Span: hour}
		client.Attempt(fixed).AssertReleasedAfter(time.Hour)
		assertHeldBack(t, fixed.Key, 0)
	})
}

func TestAJobCanBeSkippedOnceItsLimitIsReached(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name(), Limits: perHour, DontRelease: true}

		assertRan(t, client, job.Key, job)
		client.Attempt(job).AssertDeleted()
		assertHeldBack(t, job.Key, 1)
	})
}

func TestReleaseAfterSetsTheDelayOfALimitedJob(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name(), Limits: perHour, ReleaseAfter: 60}

		assertRan(t, client, job.Key, job)
		client.Attempt(job).AssertReleasedAfter(60 * time.Second)
		assertHeldBack(t, job.Key, 1)
	})
}

func TestLimitsCanDependOnTheJob(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		admin := rateLimitedJob{Key: t.Name() + "-admin", Limits: perHour, Admin: true}
		assertRan(t, client, admin.Key, admin)
		assertRan(t, client, admin.Key, admin)

		nonAdmin := rateLimitedJob{Key: t.Name() + "-non-admin", Limits: perHour}
		assertRan(t, client, nonAdmin.Key, nonAdmin)
		client.Attempt(nonAdmin).AssertReleased()
		assertHeldBack(t, nonAdmin.Key, 1)
	})
}

// globalAndTenant are the PHP tests' Limit::perHour(10)->by('global') and
// Limit::perHour(1)->by('tenant').
var globalAndTenant = []testLimit{{Max: 10, Span: hour, By: "global"}, {Max: 1, Span: hour, By: "tenant"}}

// assertEachLimitWasHitOnce checks that the global and tenant limits each
// counted one job: the global limit has 9 of its 10 left, and the tenant
// limit is free again an hour later, as it wouldn't be had the held-back
// jobs counted against it.
func assertEachLimitWasHitOnce(t *testing.T, client *laraveltest.Client) {
	t.Helper()

	global := rateLimitedJob{Key: t.Name() + "-global", Limits: globalAndTenant[:1]}
	for range 9 {
		assertRan(t, client, global.Key, global)
	}
	client.Attempt(global).AssertReleased()

	client.Travel(time.Hour)
	tenant := rateLimitedJob{Key: t.Name() + "-tenant", Limits: globalAndTenant[1:]}
	assertRan(t, client, tenant.Key, tenant)
}

func TestNoLimitIsHitWhenAnotherIsAlreadyReached(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name(), Limits: globalAndTenant}

		assertRan(t, client, job.Key, job)
		client.Attempt(job).AssertReleased()
		client.Attempt(job).AssertReleased()
		assertHeldBack(t, job.Key, 1)

		assertEachLimitWasHitOnce(t, client)
	})
}

func TestNoLimitIsHitWhenAnotherIsReachedAndTheJobIsSkipped(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		job := rateLimitedJob{Key: t.Name(), Limits: globalAndTenant, DontRelease: true}

		assertRan(t, client, job.Key, job)
		client.Attempt(job).AssertDeleted()
		client.Attempt(job).AssertDeleted()
		assertHeldBack(t, job.Key, 1)

		assertEachLimitWasHitOnce(t, client)
	})
}

// The PHP limiter counts in fixed windows, so its per-minute and per-second
// tests free the limit when the window ends. The rate package gives back one
// attempt every span/max instead, so these tests free the limit when the
// first attempt comes back: after 20 seconds for 3 a minute, and after a
// third of a second for 3 a second.
func TestAJobCanBeLimitedPerMinute(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		start := client.Now()
		job := fixedRateLimitedJob{Key: t.Name(), Max: 3, Span: time.Minute.Milliseconds()}

		for range 3 {
			assertRan(t, client, job.Key, job)
			client.Travel(time.Second)
		}

		client.Attempt(job).AssertReleased()
		client.TravelTo(start.Add(20*time.Second - time.Millisecond))
		client.Attempt(job).AssertReleased()
		assertHeldBack(t, job.Key, 3)

		client.TravelTo(start.Add(20 * time.Second))
		assertRan(t, client, job.Key, job)
	})
}

func TestAJobCanBeLimitedPerSecond(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		start := client.Now()
		job := fixedRateLimitedJob{Key: t.Name(), Max: 3, Span: time.Second.Milliseconds()}

		for range 3 {
			assertRan(t, client, job.Key, job)
			client.Travel(100 * time.Millisecond)
		}

		client.Attempt(job).AssertReleased()
		client.TravelTo(start.Add(333 * time.Millisecond))
		client.Attempt(job).AssertReleased()
		assertHeldBack(t, job.Key, 3)

		client.TravelTo(start.Add(334 * time.Millisecond))
		assertRan(t, client, job.Key, job)
	})
}

func TestARateLimiterThatReturnsAZeroLimitFailsTheAttempt(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		middleware := queue.RateLimited("test", func(context.Context) ([]queue.RateLimit, error) {
			return []queue.RateLimit{{}}, nil
		})
		err := middleware(client.Context(), func(context.Context) error {
			handle(t.Name())
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "zero rate.Limit") {
			t.Errorf("the middleware returned %v, want an error naming the zero rate.Limit", err)
		}
		assertHeldBack(t, t.Name(), 0)
	})
}

func TestAnErrorFromTheLimitsFailsTheAttempt(t *testing.T) {
	eachCacheStore(t, func(t *testing.T, client *laraveltest.Client) {
		lookup := errors.New("the plan lookup failed")
		middleware := queue.RateLimited("test", func(context.Context) ([]queue.RateLimit, error) {
			return nil, lookup
		})
		err := middleware(client.Context(), func(context.Context) error {
			handle(t.Name())
			return nil
		})
		if !errors.Is(err, lookup) {
			t.Errorf("the middleware returned %v, want the limits' error", err)
		}
		assertHeldBack(t, t.Name(), 0)
	})
}
