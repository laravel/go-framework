// Package queuetest fakes the queue in tests and runs single attempts of
// jobs.
//
// A [Fake] records the jobs an application dispatches, without pushing or
// running them:
//
//	client := laraveltest.New(t, bootstrap.Options())
//	queue := queuetest.New(client)
//
//	client.Post("/podcasts", form).AssertRedirect()
//
//	queue.AssertPushed(func(job queuetest.Job[jobs.ProcessPodcast]) bool {
//		return job.Queue == "podcasts"
//	})
package queuetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"go.laravel.com/internal/fake"
	"go.laravel.com/queue"
)

// A Fake is a fake queue: it records dispatched jobs and batches in
// place of pushing them.
type Fake struct {
	t      testing.TB
	only   []reflect.Type
	except []reflect.Type

	mu      sync.Mutex
	pushed  []queue.Pushed
	batches []queue.Batched
}

// An Option chooses which jobs the fake records.
type Option func(r *Fake)

// Only fakes only the jobs of the given values' types, such as
// jobs.ProcessPodcast{}. The others dispatch as usual.
func Only(jobs ...any) Option {
	return func(r *Fake) { r.only = append(r.only, types(jobs)...) }
}

// Except fakes every job except those of the given values' types.
func Except(jobs ...any) Option {
	return func(r *Fake) { r.except = append(r.except, types(jobs)...) }
}

// New returns a fake queue that fails t when an assertion fails. Give it
// to laraveltest.New, and the application records the jobs it dispatches
// in place of pushing them. A job the fake records doesn't run. Inside a
// transaction, a job is recorded once the transaction commits. Each job is
// stored and read back, as the queue would, so a job the queue can't store
// fails the test. Every batch is recorded, and its jobs don't run.
func New(client interface{ Context() context.Context }, with ...Option) *Fake {
	r := &Fake{}
	for _, option := range with {
		option(r)
	}
	r.t = fake.Install(client, "queuetest.New", "keep the fake that call returned, and assert on it", func(app interface{ Queue() *queue.Queue }) bool {
		return app.Queue().Fake(r)
	})

	return r
}

// Records reports whether the fake takes the job.
func (r *Fake) Records(job any) bool {
	t := reflect.TypeOf(job)

	return (len(r.only) == 0 || slices.Contains(r.only, t)) && !slices.Contains(r.except, t)
}

// Record records a job.
func (r *Fake) Record(job queue.Pushed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pushed = append(r.pushed, job)
}

// RecordBatch records a batch.
func (r *Fake) RecordBatch(batch queue.Batched) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.batches = append(r.batches, batch)
}

// Job is a job of type T that the fake recorded, with where it went.
type Job[T any] struct {
	// Job is the job as a worker would read it back.
	Job T
	ID  queue.JobID
	// Connection is the connection the dispatch named.
	Connection string
	Queue      string
	Delay      time.Duration
	// Chain holds the jobs chained after this one, in order.
	Chain []any
	// Batch is the batch the job belongs to.
	Batch queue.BatchID
}

// Pushed returns the recorded jobs of type T, in the order they were
// dispatched.
func (r *Fake) Pushed[T any]() []Job[T] {
	var jobs []Job[T]
	for _, pushed := range r.recorded() {
		if job, ok := pushed.Job.(T); ok {
			jobs = append(jobs, Job[T]{Job: job, ID: pushed.ID, Connection: pushed.Connection, Queue: pushed.Queue, Delay: pushed.Delay, Chain: pushed.Chain, Batch: pushed.Batch})
		}
	}

	return jobs
}

// AssertPushed checks that a job of type T was dispatched, and that one of
// them matches every match function.
func (r *Fake) AssertPushed[T any](match ...func(Job[T]) bool) {
	r.t.Helper()

	pushed := r.Pushed[T]()
	switch {
	case len(matching(pushed, match)) > 0:
	case len(match) > 0 && len(pushed) > 0:
		r.t.Errorf("queuetest: expected a %s that matches, but none of the %d dispatched matches", name[T](), len(pushed))
	default:
		r.t.Errorf("queuetest: expected a %s to be dispatched, but it wasn't. Dispatched: %s", name[T](), r.names())
	}
}

// AssertPushedTimes checks that times jobs of type T were dispatched.
func (r *Fake) AssertPushedTimes[T any](times int) {
	r.t.Helper()

	if pushed := len(r.Pushed[T]()); pushed != times {
		r.t.Errorf("queuetest: expected %s to be dispatched %d times, but it was dispatched %d", name[T](), times, pushed)
	}
}

// AssertNotPushed checks that no job of type T that matches every match
// function was dispatched.
func (r *Fake) AssertNotPushed[T any](match ...func(Job[T]) bool) {
	r.t.Helper()

	if found := len(matching(r.Pushed[T](), match)); found > 0 {
		r.t.Errorf("queuetest: expected no %s to be dispatched, but %d were", name[T](), found)
	}
}

// AssertNothingPushed checks that no job was dispatched.
func (r *Fake) AssertNothingPushed() {
	r.t.Helper()

	if len(r.recorded()) > 0 {
		r.t.Errorf("queuetest: expected no jobs to be dispatched. Dispatched: %s", r.names())
	}
}

// AssertChained checks that a job of type T was dispatched with a chain of
// jobs of the given values' types, in order:
//
//	fake.AssertChained[jobs.ShipOrder](jobs.RecordShipment{}, jobs.UpdateInventory{})
func (r *Fake) AssertChained[T any](next ...any) {
	r.t.Helper()

	want := types(next)
	pushed := r.Pushed[T]()
	for _, job := range pushed {
		if slices.Equal(types(job.Chain), want) {
			return
		}
	}
	if len(pushed) == 0 {
		r.t.Errorf("queuetest: expected a %s to be dispatched, but it wasn't. Dispatched: %s", name[T](), r.names())
		return
	}
	r.t.Errorf("queuetest: expected a %s with the chain %v, but it was dispatched with %v", name[T](), want, types(pushed[0].Chain))
}

// AssertPushedWithoutChain checks that a job of type T was dispatched
// without a chain of jobs after it.
func (r *Fake) AssertPushedWithoutChain[T any]() {
	r.t.Helper()

	pushed := r.Pushed[T]()
	if len(pushed) == 0 {
		r.t.Errorf("queuetest: expected a %s to be dispatched, but it wasn't. Dispatched: %s", name[T](), r.names())
		return
	}
	if !slices.ContainsFunc(pushed, func(job Job[T]) bool { return len(job.Chain) == 0 }) {
		r.t.Errorf("queuetest: expected a %s without a chain, but it was dispatched with %v", name[T](), types(pushed[0].Chain))
	}
}

// Batches returns the recorded batches, in the order they were dispatched.
func (r *Fake) Batches() []queue.Batched {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.batches)
}

// AssertBatched checks that a batch that matches was dispatched.
func (r *Fake) AssertBatched(match func(batch queue.Batched) bool) {
	r.t.Helper()

	batches := r.Batches()
	if !slices.ContainsFunc(batches, match) {
		r.t.Errorf("queuetest: expected a batch that matches, but none of the %d dispatched matches", len(batches))
	}
}

// AssertBatchCount checks that n batches were dispatched.
func (r *Fake) AssertBatchCount(n int) {
	r.t.Helper()

	if batches := len(r.Batches()); batches != n {
		r.t.Errorf("queuetest: expected %d batches to be dispatched, but %d were", n, batches)
	}
}

// AssertNothingBatched checks that no batch was dispatched.
func (r *Fake) AssertNothingBatched() {
	r.t.Helper()

	if batches := r.Batches(); len(batches) > 0 {
		r.t.Errorf("queuetest: expected no batches to be dispatched, but %d were", len(batches))
	}
}

func (r *Fake) recorded() []queue.Pushed {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.pushed)
}

func (r *Fake) names() string {
	pushed := r.recorded()
	if len(pushed) == 0 {
		return "nothing"
	}
	names := make([]string, len(pushed))
	for i, job := range pushed {
		names[i] = fmt.Sprintf("%T", job.Job)
		if named, ok := job.Job.(interface{ JobName() string }); ok {
			names[i] = named.JobName()
		}
	}

	return fmt.Sprint(names)
}

func matching[T any](jobs []Job[T], match []func(Job[T]) bool) []Job[T] {
	return slices.DeleteFunc(jobs, func(job Job[T]) bool {
		return slices.ContainsFunc(match, func(m func(Job[T]) bool) bool { return !m(job) })
	})
}

func name[T any]() string {
	return reflect.TypeFor[T]().String()
}

func types(values []any) []reflect.Type {
	t := make([]reflect.Type, len(values))
	for i, value := range values {
		t[i] = reflect.TypeOf(value)
	}

	return t
}

// An AttemptOption changes the attempt that [Attempt] runs.
type AttemptOption func(a *attemptOptions)

type attemptOptions struct {
	number int
	batch  queue.BatchID
}

// Number sets the run's number, which [queue.Attempt.Number] reports.
func Number(n int) AttemptOption {
	return func(a *attemptOptions) { a.number = n }
}

// InBatch runs the job as a job of a batch, so it may add jobs to its
// batch or cancel it.
func InBatch() AttemptOption {
	return func(a *attemptOptions) { a.batch = "queuetest-batch" }
}

// A Result is how an attempt that [Attempt] ran ended.
type Result struct {
	t testing.TB
	queue.Attempted
}

// Attempt runs one attempt of job on the application that ctx carries,
// through its middleware, as a worker would, and returns how it ended. It
// doesn't retry the job, run its Failed method, or dispatch the jobs it
// chains. The job runs as a worker runs it, without ctx's user or
// transaction, and ends with the test:
//
//	queuetest.Attempt(t, ctx, jobs.ProcessPodcast{PodcastID: podcast.ID}).
//		AssertReleasedAfter(30 * time.Second)
//
// In a test of an application, laraveltest's client.Attempt runs a job on
// the application under test.
func Attempt(t testing.TB, ctx context.Context, job any, options ...AttemptOption) *Result {
	t.Helper()

	o := attemptOptions{number: 1}
	for _, option := range options {
		option(&o)
	}

	return &Result{t: t, Attempted: queue.From(ctx).Attempt(t.Context(), job, o.number, o.batch)}
}

func (r *Result) expect(outcome queue.Outcome) bool {
	r.t.Helper()

	if r.Outcome != outcome {
		detail := ""
		if r.Err != nil {
			detail = ": " + r.Err.Error()
		}
		r.t.Errorf("queuetest: expected the job to have %s, but it %s%s", outcome, r.Outcome, detail)

		return false
	}

	return true
}

// AssertSucceeded checks that the job's Handle returned nil.
func (r *Result) AssertSucceeded() *Result {
	r.t.Helper()
	r.expect(queue.Succeeded)

	return r
}

// AssertReleased checks that the job released itself.
func (r *Result) AssertReleased() *Result {
	r.t.Helper()
	r.expect(queue.Released)

	return r
}

// AssertReleasedAfter checks that the job released itself with the delay.
func (r *Result) AssertReleasedAfter(delay time.Duration) *Result {
	r.t.Helper()
	if r.expect(queue.Released) && r.Delay != delay {
		r.t.Errorf("queuetest: expected the job to be released for %s, but it was released for %s", delay, r.Delay)
	}

	return r
}

// AssertDeleted checks that the job deleted itself.
func (r *Result) AssertDeleted() *Result {
	r.t.Helper()
	r.expect(queue.Deleted)

	return r
}

// AssertFailed checks that the job failed.
func (r *Result) AssertFailed() *Result {
	r.t.Helper()
	r.expect(queue.Failed)

	return r
}

// AssertFailedWith checks that the job failed with an error that
// errors.Is target.
func (r *Result) AssertFailedWith(target error) *Result {
	r.t.Helper()
	if r.expect(queue.Failed) && !errors.Is(r.Err, target) {
		r.t.Errorf("queuetest: expected the job to fail with %v, but it failed with %v", target, r.Err)
	}

	return r
}

// AssertChained checks that the job added jobs of the given values' types
// to its chain, in the order they would run:
//
//	client.Attempt(jobs.ProcessPodcast{PodcastID: 42}).
//		AssertSucceeded().
//		AssertChained(jobs.TranscribePodcast{})
//
// Read Chained to check the added jobs' fields.
func (r *Result) AssertChained(next ...any) *Result {
	r.t.Helper()
	if got, want := types(r.Chained), types(next); !slices.Equal(got, want) {
		r.t.Errorf("queuetest: expected the job to chain %v, but it chained %v", want, got)
	}

	return r
}

// AssertBatchCancelled checks that the job cancelled its batch.
func (r *Result) AssertBatchCancelled() *Result {
	r.t.Helper()
	if !r.CancelledBatch {
		r.t.Errorf("queuetest: expected the job to cancel its batch, but it didn't")
	}

	return r
}
