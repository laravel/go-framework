package queue_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
)

// handled records which test jobs ran, by key, since a job is rebuilt from
// its JSON and can't hold the test's own values.
var handled sync.Map

func handle(key string) { handled.Store(key, true) }

func ran(key string) bool {
	_, ok := handled.Load(key)
	return ok
}

// skipTestJob mirrors SkipTestJob: Skip is the condition, given as a bool or,
// with Closure, as a function, and Unless uses SkipUnless.
type skipTestJob struct {
	Key     string
	Skip    bool
	Closure bool
	Unless  bool
}

func (j skipTestJob) Middleware() []queue.Middleware {
	if j.Closure {
		skip := func(context.Context) bool { return j.Skip }
		if j.Unless {
			return []queue.Middleware{queue.SkipUnless(skip)}
		}
		return []queue.Middleware{queue.SkipWhen(skip)}
	}
	if j.Unless {
		return []queue.Middleware{queue.SkipUnless(j.Skip)}
	}

	return []queue.Middleware{queue.SkipWhen(j.Skip)}
}

func (j skipTestJob) Handle(ctx context.Context) error {
	handle(j.Key)
	return nil
}

// releaseTestJob mirrors ReleaseTestJob, releasing for After seconds, or
// with no delay given when After is zero.
type releaseTestJob struct {
	Key     string
	Release bool
	Closure bool
	Unless  bool
	After   int
}

func (j releaseTestJob) Middleware() []queue.Middleware {
	var delay []time.Duration
	if j.After != 0 {
		delay = append(delay, time.Duration(j.After)*time.Second)
	}
	if j.Closure {
		release := func(context.Context) bool { return j.Release }
		if j.Unless {
			return []queue.Middleware{queue.ReleaseUnless(release, delay...)}
		}
		return []queue.Middleware{queue.ReleaseWhen(release, delay...)}
	}
	if j.Unless {
		return []queue.Middleware{queue.ReleaseUnless(j.Release, delay...)}
	}

	return []queue.Middleware{queue.ReleaseWhen(j.Release, delay...)}
}

func (j releaseTestJob) Handle(ctx context.Context) error {
	handle(j.Key)
	return nil
}

// skipCancelledBatchTestJob mirrors SkipCancelledBatchableTestJob.
type skipCancelledBatchTestJob struct{ Key string }

func (skipCancelledBatchTestJob) Middleware() []queue.Middleware {
	return []queue.Middleware{queue.SkipIfBatchCancelled()}
}

func (j skipCancelledBatchTestJob) Handle(ctx context.Context) error {
	handle(j.Key)
	return nil
}

// errInvalidArgument and errLogic stand in for PHP's InvalidArgumentException
// and LogicException.
var (
	errInvalidArgument = errors.New("invalid argument")
	errLogic           = errors.New("logic error")
)

// typedError is an error matched by its type.
type typedError struct{ msg string }

func (e *typedError) Error() string { return e.msg }

// failOnErrorTestJob mirrors FailOnExceptionMiddlewareTestJob: it returns
// the error Throws names, has two tries, and Match picks its middleware.
type failOnErrorTestJob struct {
	Throws string
	Value  string
	Match  string
}

func (failOnErrorTestJob) JobOptions() queue.Options { return queue.Options{Tries: 2} }

func (j failOnErrorTestJob) Middleware() []queue.Middleware {
	switch j.Match {
	case "value":
		return []queue.Middleware{queue.FailOnErrorFunc(func(error) bool { return j.Value == "abc" })}
	case "type":
		return []queue.Middleware{queue.FailOnErrorType[*typedError]()}
	case "always":
		return []queue.Middleware{queue.FailOnErrorFunc(func(error) bool { return true })}
	}

	return []queue.Middleware{queue.FailOnError(errInvalidArgument)}
}

func (j failOnErrorTestJob) Handle(ctx context.Context) error {
	switch j.Throws {
	case "invalid argument":
		return errInvalidArgument
	case "logic":
		return errLogic
	case "typed":
		return &typedError{msg: "typed"}
	case "panic":
		panic("boom")
	case "release":
		return queue.Release(time.Minute)
	}

	return nil
}

var middlewareTestJobs = []any{skipTestJob{}, releaseTestJob{}, skipCancelledBatchTestJob{}, failOnErrorTestJob{}}

func middlewareClient(t *testing.T) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{Jobs: middlewareTestJobs})
}

// assertSkipped runs job and checks that it left the queue, as PHP's
// isDeleted, and whether its Handle ran.
func assertSkipped(t *testing.T, job skipTestJob, wantSkipped bool) {
	t.Helper()
	middlewareClient(t).Attempt(job).AssertSucceeded()
	if got := ran(job.Key); got == wantSkipped {
		t.Errorf("the job's Handle ran = %t, want %t", got, !wantSkipped)
	}
}

func TestSkipWhenSkipsTheJobWhenTheConditionIsTrue(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: true}, true)
}

func TestSkipWhenAcceptsAFunction(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: true, Closure: true}, true)
}

func TestSkipWhenRunsTheJobWhenTheConditionIsFalse(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: false}, false)
}

func TestSkipWhenRunsTheJobWhenTheFunctionReturnsFalse(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: false, Closure: true}, false)
}

func TestSkipUnlessRunsTheJobWhenTheConditionIsTrue(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: true, Unless: true}, false)
}

func TestSkipUnlessRunsTheJobWhenTheFunctionReturnsTrue(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: true, Closure: true, Unless: true}, false)
}

func TestSkipUnlessSkipsTheJobWhenTheConditionIsFalse(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: false, Unless: true}, true)
}

func TestSkipUnlessSkipsTheJobWhenTheFunctionReturnsFalse(t *testing.T) {
	assertSkipped(t, skipTestJob{Key: t.Name(), Skip: false, Closure: true, Unless: true}, true)
}

// assertReleased runs job and checks that it was released for after
// without running.
func assertReleased(t *testing.T, job releaseTestJob, after time.Duration) {
	t.Helper()
	middlewareClient(t).Attempt(job).AssertReleasedAfter(after)
	if ran(job.Key) {
		t.Error("the released job's Handle ran")
	}
}

// assertRan runs job and checks that it ran and wasn't released.
func assertRan(t *testing.T, job releaseTestJob) {
	t.Helper()
	middlewareClient(t).Attempt(job).AssertSucceeded()
	if !ran(job.Key) {
		t.Error("the job's Handle didn't run")
	}
}

func TestReleaseWhenReleasesTheJobWhenTheConditionIsTrue(t *testing.T) {
	assertReleased(t, releaseTestJob{Key: t.Name(), Release: true, After: 60}, time.Minute)
}

func TestReleaseWhenAcceptsAFunction(t *testing.T) {
	assertReleased(t, releaseTestJob{Key: t.Name(), Release: true, Closure: true, After: 60}, time.Minute)
}

func TestReleaseWhenRunsTheJobWhenTheConditionIsFalse(t *testing.T) {
	assertRan(t, releaseTestJob{Key: t.Name(), Release: false})
}

func TestReleaseWhenRunsTheJobWhenTheFunctionReturnsFalse(t *testing.T) {
	assertRan(t, releaseTestJob{Key: t.Name(), Release: false, Closure: true})
}

func TestReleaseWhenHasNoDelayByDefault(t *testing.T) {
	assertReleased(t, releaseTestJob{Key: t.Name(), Release: true}, 0)
}

func TestReleaseUnlessRunsTheJobWhenTheConditionIsTrue(t *testing.T) {
	assertRan(t, releaseTestJob{Key: t.Name(), Release: true, Unless: true})
}

func TestReleaseUnlessRunsTheJobWhenTheFunctionReturnsTrue(t *testing.T) {
	assertRan(t, releaseTestJob{Key: t.Name(), Release: true, Closure: true, Unless: true})
}

func TestReleaseUnlessReleasesTheJobWhenTheConditionIsFalse(t *testing.T) {
	assertReleased(t, releaseTestJob{Key: t.Name(), Release: false, Unless: true, After: 60}, time.Minute)
}

func TestReleaseUnlessReleasesTheJobWhenTheFunctionReturnsFalse(t *testing.T) {
	assertReleased(t, releaseTestJob{Key: t.Name(), Release: false, Closure: true, Unless: true, After: 60}, time.Minute)
}

func TestJobsAreSkippedOnceTheirBatchIsCancelled(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	client := laraveltest.New(t, laravel.Options{Config: cfg, Jobs: middlewareTestJobs, Drivers: []db.Driver{sqlite.Driver}})
	ctx := client.Context()
	if err := queue.CreateTables(ctx); err != nil {
		t.Fatal(err)
	}
	q := queue.From(ctx)
	// In tests every connection runs its jobs at once, so the batch's own
	// job notes under another key than the attempted one.
	batch := func(key string) queue.BatchID {
		id, err := q.Batch(skipCancelledBatchTestJob{Key: key + "-dispatched"}).Dispatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	before := skipCancelledBatchTestJob{Key: t.Name() + "-before"}
	if got := q.Attempt(ctx, before, 1, batch(before.Key)); got.Outcome != queue.Succeeded {
		t.Errorf("the job of a running batch %s (%v), want succeeded", got.Outcome, got.Err)
	}
	if !ran(before.Key) {
		t.Error("the job of a running batch didn't run")
	}

	after := skipCancelledBatchTestJob{Key: t.Name() + "-after"}
	cancelled := batch(after.Key)
	if err := q.CancelBatch(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	if got := q.Attempt(ctx, after, 1, cancelled); got.Outcome != queue.Deleted {
		t.Errorf("the job of a cancelled batch %s (%v), want deleted", got.Outcome, got.Err)
	}
	if ran(after.Key) {
		t.Error("the job of a cancelled batch ran")
	}

	alone := skipCancelledBatchTestJob{Key: t.Name() + "-alone"}
	if got := q.Attempt(ctx, alone, 1, ""); got.Outcome != queue.Succeeded || !ran(alone.Key) {
		t.Errorf("a job outside a batch %s, want it to run and succeed", got.Outcome)
	}
}

func TestAMatchingErrorFailsTheJobWithoutRetrying(t *testing.T) {
	tests := []struct {
		name         string
		throws       string
		thrown       error
		expectToFail bool
	}{
		{"exception is in list", "invalid argument", errInvalidArgument, true},
		{"exception is not in list", "logic", errLogic, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := middlewareClient(t).Attempt(failOnErrorTestJob{Throws: tt.throws}).AssertFailedWith(tt.thrown)
			if failed := !r.Retryable; failed != tt.expectToFail {
				t.Errorf("the job failed for good = %t, want %t", failed, tt.expectToFail)
			}
		})
	}
}

func TestTheMatchFunctionCanReadTheJob(t *testing.T) {
	tests := []struct {
		value        string
		expectToFail bool
	}{
		{"abc", true},
		{"tots", false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			r := middlewareClient(t).Attempt(failOnErrorTestJob{Throws: "invalid argument", Value: tt.value, Match: "value"}).AssertFailedWith(errInvalidArgument)
			if failed := !r.Retryable; failed != tt.expectToFail {
				t.Errorf("the job failed for good = %t, want %t", failed, tt.expectToFail)
			}
		})
	}
}

func TestFailOnErrorTypeMatchesTheErrorsType(t *testing.T) {
	client := middlewareClient(t)
	if r := client.Attempt(failOnErrorTestJob{Throws: "typed", Match: "type"}).AssertFailed(); r.Retryable {
		t.Error("the job with an error of the type will be retried, want it failed for good")
	}
	if r := client.Attempt(failOnErrorTestJob{Throws: "logic", Match: "type"}).AssertFailed(); !r.Retryable {
		t.Error("the job with an error of another type failed for good, want it retried")
	}
}

func TestFailOnErrorFuncSeesAPanicInTheJob(t *testing.T) {
	r := middlewareClient(t).Attempt(failOnErrorTestJob{Throws: "panic", Match: "always"}).AssertFailed()
	if _, ok := errors.AsType[*queue.PanicError](r.Err); !ok || r.Retryable {
		t.Errorf("the panicking job failed with %v, retryable %t; want a *queue.PanicError, failed for good", r.Err, r.Retryable)
	}
}

func TestFailOnErrorFuncLeavesAReleaseAndASuccessAlone(t *testing.T) {
	client := middlewareClient(t)
	client.Attempt(failOnErrorTestJob{Throws: "release", Match: "always"}).AssertReleasedAfter(time.Minute)
	client.Attempt(failOnErrorTestJob{Match: "always"}).AssertSucceeded()
}
