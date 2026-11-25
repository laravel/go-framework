package queue

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
)

// Release puts the job back on its queue, to run again once delay passes.
// Return it from a job's Handle or a middleware:
//
//	if !podcast.Uploaded {
//		return queue.Release(30 * time.Second)
//	}
//
// The next run counts toward the job's Tries, so a job that releases itself
// often needs a RetryFor instead.
func Release(delay time.Duration) error {
	return &released{delay: max(delay, 0)}
}

// Delete removes the job without running it again. Return it from a job's
// Handle or a middleware, such as when the job's row is gone and the work no
// longer matters.
func Delete() error {
	return errDeleted
}

// Fail fails the job for good with err, without retrying it.
func Fail(err error) error {
	if err == nil {
		err = errors.New("queue: the job failed")
	}

	return &failed{err: err}
}

type released struct{ delay time.Duration }

func (r *released) Error() string {
	return fmt.Sprintf("queue: the job released itself for %s", r.delay)
}

var errDeleted = errors.New("queue: the job deleted itself")

type failed struct{ err error }

func (f *failed) Error() string { return f.err.Error() }

func (f *failed) Unwrap() error { return f.err }

// A TimeoutError is the error of a run that took longer than its job's
// Timeout. The run's context ends with it as its cause, so a job that waits
// on the context stops.
type TimeoutError struct {
	Timeout time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("queue: the job ran longer than its %s timeout", e.Timeout)
}

// A PanicError is a job that panicked. The worker treats it as an error,
// so the job may be retried.
type PanicError struct {
	Value any
	Stack []byte
}

func newPanicError(value any) *PanicError {
	return &PanicError{Value: value, Stack: debug.Stack()}
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("queue: the job panicked: %v", e.Value)
}

// An Attempt is one run of a job. A job reads it from its context with
// [AttemptOf] to learn which run it is, or to add jobs to its chain or
// batch.
type Attempt struct {
	id         JobID
	name       string
	connection string
	queue      string
	number     int
	batch      BatchID

	mu        sync.Mutex
	prepended []link
	appended  []link
	added     []link
	cancel    bool
	// queue is the queue that builds the jobs it adds.
	q *Queue
	// errs are the jobs that couldn't be added.
	errs []error
}

type attemptKey struct{}

// AttemptOf returns the run of the job that ctx belongs to. It panics when
// ctx doesn't belong to a job's run, since only a job, its middleware, and
// its Failed method have one.
func AttemptOf(ctx context.Context) *Attempt {
	attempt, ok := ctx.Value(attemptKey{}).(*Attempt)
	if !ok {
		panic("queue: AttemptOf needs the context of a job's run, which Handle, its middleware, and Failed receive")
	}

	return attempt
}

// ID is the ID that the dispatch returned.
func (a *Attempt) ID() JobID { return a.id }

// Name is the job's name, such as app/jobs.ProcessPodcast.
func (a *Attempt) Name() string { return a.name }

// Connection is the connection the job came from.
func (a *Attempt) Connection() string { return a.connection }

// Queue is the queue the job came from.
func (a *Attempt) Queue() string { return a.queue }

// Number counts the job's runs, starting at 1.
func (a *Attempt) Number() int { return a.number }

// Batch is the batch the job belongs to, or "" when it belongs to none.
func (a *Attempt) Batch() BatchID { return a.batch }

// PrependToChain runs jobs next, before the rest of the job's chain. A job
// that isn't in a chain starts one. The jobs join only if the job succeeds
// or deletes itself.
func (a *Attempt) PrependToChain(jobs ...any) {
	a.add(&a.prepended, jobs)
}

// AppendToChain runs jobs at the end of the job's chain.
func (a *Attempt) AppendToChain(jobs ...any) {
	a.add(&a.appended, jobs)
}

// AddToBatch adds jobs to the job's batch, which waits for them before it
// finishes. It panics when the job isn't in a batch.
func (a *Attempt) AddToBatch(jobs ...any) {
	if a.batch == "" {
		panic("queue: AddToBatch needs a job of a batch")
	}
	a.add(&a.added, jobs)
}

// CancelBatch cancels the job's batch once the job returns: the jobs that
// haven't run yet are skipped, and the batch's Then callbacks never run. It
// panics when the job isn't in a batch.
func (a *Attempt) CancelBatch() {
	if a.batch == "" {
		panic("queue: CancelBatch needs a job of a batch")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel = true
}

func (a *Attempt) add(into *[]link, jobs []any) {
	links, err := a.q.links(jobs)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.errs = append(a.errs, err)
		return
	}
	*into = append(*into, links...)
}

// Outcome is how a run of a job ended, as the worker reports it.
type Outcome int

const (
	// Succeeded is a job whose Handle returned nil.
	Succeeded Outcome = iota
	// Released is a job that released itself, to run again later.
	Released
	// Deleted is a job that deleted itself, or whose batch was cancelled.
	Deleted
	// Debounced is a job that a later dispatch replaced.
	Debounced
	// MissingModels is a job deleted without running because the row of
	// one of its models is gone, which ends its chain.
	MissingModels
	// Retrying is a job that failed, and runs again after its backoff.
	Retrying
	// Failed is a job that failed for good.
	Failed
)

// String is how the worker prints the outcome.
func (o Outcome) String() string {
	return [...]string{"succeeded", "released", "deleted", "debounced", "missing models", "retrying", "failed"}[o]
}

// resultKind is how a run ended, before the worker settles it.
type resultKind int

const (
	ranSucceeded resultKind = iota
	ranReleased
	ranDeleted
	ranFailed
	// ranSkipped is a job that didn't run, because its batch was cancelled.
	ranSkipped
	// ranDebounced is a job that a later dispatch replaced.
	ranDebounced
	// ranMissingModels is a job that didn't run, because its models' rows
	// are gone.
	ranMissingModels
)

// result is how a run ended: its kind, a release's delay, and a failure's
// error and whether it may be retried.
type result struct {
	kind  resultKind
	delay time.Duration
	err   error
	retry bool
}

// outcome is how the worker reports a run that ended as k, unless it
// failed and is retried.
func (k resultKind) outcome() Outcome {
	return [...]Outcome{ranSucceeded: Succeeded, ranReleased: Released, ranDeleted: Deleted, ranFailed: Failed, ranSkipped: Deleted, ranDebounced: Debounced, ranMissingModels: MissingModels}[k]
}

// waitForLimit turns a rate limit's refusal into a release until the limit
// allows the job, as [Release] would, or into a failure for good when that
// wait runs past the job's RetryFor.
func (r result) waitForLimit(ctx context.Context, p *payload, options Options) result {
	delay, limited := rateLimited(r.err)
	switch {
	case r.kind != ranFailed || !r.retry || !limited:
		return r
	case expiresWithin(ctx, p, options, delay):
		r.retry = false
		return r
	}

	return result{kind: ranReleased, delay: delay}
}

func failure(err error, retry bool) result {
	return result{kind: ranFailed, err: err, retry: retry}
}

// ended reads what a job's error asks for: success, a release, a deletion,
// or a failure, and whether a failure may be retried.
func ended(err error) result {
	var r *released
	var f *failed
	var undecodable *UndecodableError
	switch {
	case err == nil:
		return result{kind: ranSucceeded}
	case errors.As(err, &r):
		return result{kind: ranReleased, delay: r.delay}
	case errors.Is(err, errDeleted):
		return result{kind: ranDeleted}
	case errors.As(err, &f):
		return failure(f.err, false)
	case errors.As(err, &undecodable):
		return failure(err, false)
	}

	return failure(err, true)
}

// rateLimited reports how long a job must wait when err is a rate limit's
// refusal, such as a *rate.TooManyAttemptsError: an error that responds with 429
// Too Many Requests and a Retry-After header in seconds.
func rateLimited(err error) (time.Duration, bool) {
	limited, ok := errors.AsType[interface {
		error
		StatusCode() int
		Header() http.Header
	}](err)
	if !ok || limited.StatusCode() != http.StatusTooManyRequests {
		return 0, false
	}
	seconds, parseErr := strconv.Atoi(limited.Header().Get("Retry-After"))
	if parseErr != nil || seconds < 0 {
		return 0, false
	}

	return time.Duration(seconds) * time.Second, true
}
