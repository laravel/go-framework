package laravel_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/redis"
)

// errWhoops is the error the throttled jobs return, as the PHP tests throw
// RuntimeException('Whoops!'), in lower case for Go.
var errWhoops = errors.New("whoops")

// throttledJob notes "handled" under Key each time it runs, then returns
// errWhoops unless Succeed is set. Its ThrottlesExceptions middleware allows
// Max errors in DecaySeconds, keyed by By when it's set, and its other fields
// add the middleware's options.
type throttledJob struct {
	Key          string
	By           string
	Max          int
	DecaySeconds int
	Succeed      bool
	Delete       bool
	Fail         bool
	// BackoffMinutes releases the job for this many minutes after an error,
	// noting the error under Key.
	BackoffMinutes int
	// Report is "" for no reporting, "all" for Report(), or "true" or
	// "false" for Report with a function returning that.
	Report string
}

func (j throttledJob) Middleware() []queue.Middleware {
	var options []queue.ThrottleOption
	if j.By != "" {
		options = append(options, queue.By(j.By))
	}
	if j.Delete {
		options = append(options, queue.DeleteWhen(func(err error) bool { return errors.Is(err, errWhoops) }))
	}
	if j.Fail {
		options = append(options, queue.FailWhen(func(err error) bool { return errors.Is(err, errWhoops) }))
	}
	if j.BackoffMinutes > 0 {
		options = append(options, queue.BackoffWith(func(err error) time.Duration {
			note(j.Key, "backoff for "+err.Error())
			return time.Duration(j.BackoffMinutes) * time.Minute
		}))
	}
	switch j.Report {
	case "all":
		options = append(options, queue.Report())
	case "true", "false":
		report := j.Report == "true"
		options = append(options, queue.Report(func(error) bool { return report }))
	}

	return []queue.Middleware{queue.ThrottlesExceptions(j.Max, time.Duration(j.DecaySeconds)*time.Second, options...)}
}

func (j throttledJob) Handle(ctx context.Context) error {
	note(j.Key, "handled")
	if j.Succeed {
		return nil
	}

	return errWhoops
}

// namedThrottledJob is a throttledJob with a custom name, as a PHP job with
// a displayName method.
type namedThrottledJob struct{ throttledJob }

func (namedThrottledJob) JobName() string { return `App\Actions\ThrottlesExceptionsTestAction` }

var throttledJobs = []any{throttledJob{}, namedThrottledJob{}, releasingJob{}}

// throttleClient returns a test application running the throttled jobs,
// whose reported errors are counted in reports.
func throttleClient(t *testing.T, reports *atomic.Int32) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, throttleOptions(reports))
}

// throttleOptions returns options for an application running the throttled
// jobs, whose reported errors are counted in reports.
func throttleOptions(reports *atomic.Int32) laravel.Options {
	options := laravel.Options{Jobs: throttledJobs}
	options.Errors.Report = func(ctx context.Context, err error) {
		if reports != nil && errors.Is(err, errWhoops) {
			reports.Add(1)
		}
	}

	return options
}

// handled reports how many times the job noted under key ran.
func handled(key string) int {
	return len(slices.DeleteFunc(noted(key), func(what string) bool { return what != "handled" }))
}

// attemptThrottled runs one attempt of job and checks that it was released
// for a delay within [least, most], and whether its handler ran.
func attemptThrottled(t *testing.T, client *laraveltest.Client, job throttledJob, least, most time.Duration, ran bool) {
	t.Helper()

	before := handled(job.Key)
	result := client.Attempt(job).AssertReleased()
	if result.Delay < least || result.Delay > most {
		t.Errorf("the job was released for %s, want between %s and %s", result.Delay, least, most)
	}
	if got := handled(job.Key) > before; got != ran {
		t.Errorf("the job's handler ran: %t, want %t", got, ran)
	}
}

func TestTheCircuitOpensAfterRepeatedErrors(t *testing.T) {
	eachThrottleCache(t, func(t *testing.T, client *laraveltest.Client, by string) {
		job := throttledJob{Key: noteKey(t), By: by, Max: 2, DecaySeconds: 600}

		attemptThrottled(t, client, job, 0, 0, true)
		attemptThrottled(t, client, job, 0, 0, true)
		attemptThrottled(t, client, job, 590*time.Second, 610*time.Second, false)
	})
}

func TestTheCircuitStaysClosedForSuccessfulJobs(t *testing.T) {
	eachThrottleCache(t, func(t *testing.T, client *laraveltest.Client, by string) {
		job := throttledJob{Key: noteKey(t), By: by, Max: 2, DecaySeconds: 600, Succeed: true}

		for range 3 {
			client.Attempt(job).AssertSucceeded()
		}
		if got := handled(job.Key); got != 3 {
			t.Errorf("the job ran %d times, want 3", got)
		}
	})
}

func TestTheCircuitResetsAfterASuccess(t *testing.T) {
	eachThrottleCache(t, func(t *testing.T, client *laraveltest.Client, by string) {
		failing := throttledJob{Key: noteKey(t), By: by, Max: 2, DecaySeconds: 600}
		succeeding := failing
		succeeding.Succeed = true

		attemptThrottled(t, client, failing, 0, 0, true)
		client.Attempt(succeeding).AssertSucceeded()
		attemptThrottled(t, client, failing, 0, 0, true)
		attemptThrottled(t, client, failing, 0, 0, true)
		attemptThrottled(t, client, failing, 590*time.Second, 610*time.Second, false)
	})
}

func TestAnErrorCanDeleteTheJob(t *testing.T) {
	client := throttleClient(t, nil)
	job := throttledJob{Key: noteKey(t), Max: 2, DecaySeconds: 600, Delete: true}

	client.Attempt(job).AssertDeleted()
	if got := handled(job.Key); got != 1 {
		t.Errorf("the job ran %d times, want once", got)
	}
}

func TestAnErrorCanFailTheJob(t *testing.T) {
	client := throttleClient(t, nil)
	job := throttledJob{Key: noteKey(t), Max: 2, DecaySeconds: 600, Fail: true}

	result := client.Attempt(job).AssertFailedWith(errWhoops)
	if result.Retryable {
		t.Error("the failed job is Retryable, want it failed for good")
	}
	if got := handled(job.Key); got != 1 {
		t.Errorf("the job ran %d times, want once", got)
	}
}

// throttleStart is the time the timed tests start at, as the PHP tests set
// Carbon's test time to 2000-00-00 00:00:00.000.
var throttleStart = time.Date(1999, time.November, 30, 0, 0, 0, 0, time.UTC)

// assertLimitedOverDecay checks that a job whose middleware allows max
// errors in decaySeconds runs and returns errors times, step apart, then is
// released without running until decayed after the first error has passed.
func assertLimitedOverDecay(t *testing.T, max, decaySeconds, errors int, step, decayed time.Duration) {
	t.Helper()

	client := throttleClient(t, nil)
	job := throttledJob{Key: noteKey(t), Max: max, DecaySeconds: decaySeconds}
	client.TravelTo(throttleStart)

	for range errors {
		attemptThrottled(t, client, job, 0, 0, true)
		client.Travel(step)
	}
	attemptThrottled(t, client, job, 0, decayed+3*time.Second, false)

	client.TravelTo(throttleStart.Add(decayed - time.Millisecond))
	attemptThrottled(t, client, job, 0, 3*time.Second+time.Millisecond, false)

	client.TravelTo(throttleStart.Add(decayed))
	attemptThrottled(t, client, job, 0, 0, true)
}

func TestErrorsCanBeLimitedPerMinute(t *testing.T) {
	assertLimitedOverDecay(t, 3, 60, 3, time.Second, time.Minute)
}

func TestErrorsCanBeLimitedPerSecond(t *testing.T) {
	assertLimitedOverDecay(t, 3, 1, 3, 100*time.Millisecond, time.Second)
}

func TestTheDefaultsAreTenErrorsInTenMinutes(t *testing.T) {
	assertLimitedOverDecay(t, 0, 0, 10, time.Second, 10*time.Minute)
}

func TestTheBackoffCanDependOnTheError(t *testing.T) {
	eachThrottleCache(t, func(t *testing.T, client *laraveltest.Client, by string) {
		job := throttledJob{Key: noteKey(t), By: by, BackoffMinutes: 5}

		client.Attempt(job).AssertReleasedAfter(300 * time.Second)
		if want := []string{"handled", "backoff for whoops"}; !slices.Equal(noted(job.Key), want) {
			t.Errorf("noted %q, want %q", noted(job.Key), want)
		}
	})
}

func TestThrottledErrorsCanBeReported(t *testing.T) {
	eachThrottleCacheReporting(t, func(t *testing.T, client *laraveltest.Client, by string, reports *atomic.Int32) {
		key := noteKey(t)
		for _, report := range []string{"all", "true", "false"} {
			client.Attempt(throttledJob{Key: key, By: by, Report: report}).AssertReleased()
		}

		if got := reports.Load(); got != 2 {
			t.Errorf("the application reported %d errors, want 2", got)
		}
	})
}

// throttleCount returns the count of errors kept under the hash of name.
func throttleCount(t *testing.T, client *laraveltest.Client, name string) int64 {
	t.Helper()

	hash := sha256.Sum256([]byte(name))
	count, _, err := cache.Get[int64](client.Context(), "laravel_throttles_exceptions:"+hex.EncodeToString(hash[:16]))
	if err != nil {
		t.Fatal(err)
	}

	return count
}

func TestTheKeyDefaultsToTheJobName(t *testing.T) {
	client := throttleClient(t, nil)

	client.Attempt(throttledJob{Key: noteKey(t)}).AssertReleased()
	if got := throttleCount(t, client, "go.laravel.com_test.throttledJob"); got != 1 {
		t.Errorf("the job's name counted %d errors, want 1", got)
	}

	// Each job of the type shares the count.
	first, second := throttledJob{Key: noteKey(t), Max: 2}, throttledJob{Key: noteKey(t), Max: 2}
	attemptThrottled(t, client, first, 0, 0, true)
	attemptThrottled(t, client, second, 3*time.Second, 10*time.Minute+3*time.Second, false)
}

func TestTheKeyUsesTheJobsCustomName(t *testing.T) {
	client := throttleClient(t, nil)

	client.Attempt(namedThrottledJob{throttledJob{Key: noteKey(t)}}).AssertReleased()
	if got := throttleCount(t, client, `App\Actions\ThrottlesExceptionsTestAction`); got != 1 {
		t.Errorf("the job's custom name counted %d errors, want 1", got)
	}
	if got := throttleCount(t, client, "go.laravel.com_test.namedThrottledJob"); got != 0 {
		t.Errorf("the job's type name counted %d errors, want none", got)
	}
}

func TestReturningAReleaseIsNotCountedAsAnError(t *testing.T) {
	client := throttleClient(t, nil)
	job := releasingJob{throttledJob{Key: noteKey(t), Max: 1, DecaySeconds: 600}}

	// A job that releases itself clears the count, as a success does, so it
	// runs each time rather than waiting out the decay.
	client.Attempt(job).AssertReleasedAfter(time.Minute)
	client.Attempt(job).AssertReleasedAfter(time.Minute)
	if got := handled(job.Key); got != 2 {
		t.Errorf("the job ran %d times, want 2", got)
	}
}

// releasingJob is a throttledJob whose handler releases it for a minute.
type releasingJob struct{ throttledJob }

func (j releasingJob) Handle(ctx context.Context) error {
	note(j.Key, "handled")

	return queue.Release(time.Minute)
}

// eachThrottleCache runs test on an application with a memory cache, and
// again on one with a Redis cache when LARAVEL_TEST_REDIS_URL is set, as the
// PHP tests run ThrottlesExceptions and ThrottlesExceptionsWithRedis. by is
// a key the test's jobs share, unique to the run.
func eachThrottleCache(t *testing.T, test func(t *testing.T, client *laraveltest.Client, by string)) {
	eachThrottleCacheReporting(t, func(t *testing.T, client *laraveltest.Client, by string, _ *atomic.Int32) {
		test(t, client, by)
	})
}

func eachThrottleCacheReporting(t *testing.T, test func(t *testing.T, client *laraveltest.Client, by string, reports *atomic.Int32)) {
	t.Run("memory", func(t *testing.T) {
		var reports atomic.Int32
		test(t, throttleClient(t, &reports), "test", &reports)
	})

	t.Run("redis", func(t *testing.T) {
		url := os.Getenv("LARAVEL_TEST_REDIS_URL")
		if url == "" {
			t.Skip("LARAVEL_TEST_REDIS_URL isn't set")
		}
		options, err := goredis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		options.DB = 14
		values := goredis.NewClient(options)
		t.Cleanup(func() { _ = values.Close() })
		if err := values.Ping(t.Context()).Err(); err != nil {
			t.Fatal(err)
		}

		cfg := laraveltest.Config()
		cfg.Cache.Store = "redis"
		var reports atomic.Int32
		appOptions := throttleOptions(&reports)
		appOptions.Config = cfg
		appOptions.CacheStores = map[string]cache.Store{"redis": redis.NewCacheStore(values, values)}
		by := noteKey(t)
		client := laraveltest.New(t, appOptions)
		t.Cleanup(func() {
			ctx := context.WithoutCancel(client.Context())
			_ = cache.Forget(ctx, "laravel_throttles_exceptions:"+by)
			_ = cache.Forget(ctx, "laravel_throttles_exceptions:"+by+":timer")
		})

		test(t, client, by, &reports)
	})
}
