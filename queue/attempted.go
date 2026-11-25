package queue

import (
	"context"
	"time"
)

// Attempted is how one attempt of a job ended, as [Queue.Attempt] reports
// it.
type Attempted struct {
	// Outcome is Succeeded, Released, Deleted, MissingModels, or Failed.
	Outcome Outcome
	// Delay is a release's delay.
	Delay time.Duration
	// Err is a failure's error.
	Err error
	// Retryable reports whether the worker would retry the failure, when
	// the job's options allow another try.
	Retryable bool
	// Chained holds the jobs the attempt added to its chain, in the order
	// they would run.
	Chained []any
	// AddedToBatch holds the jobs the attempt added to its batch.
	AddedToBatch []any
	// CancelledBatch reports whether the attempt cancelled its batch.
	CancelledBatch bool
}

// Attempt runs one attempt of job through its middleware, as a worker
// would, for tests. It doesn't retry the job, run its Failed method, or
// dispatch the jobs it chains. number sets [Attempt.Number], and a batch
// other than "" makes it a job of that batch. queuetest.Attempt wraps it
// with assertions.
func (q *Queue) Attempt(ctx context.Context, job any, number int, batch BatchID) Attempted {
	e, options, err := q.encode(job)
	if err != nil {
		return Attempted{Outcome: Failed, Err: err}
	}
	dispatched := q.routed(ctx, e, options)
	p := dispatched.p
	p.DebounceID, p.Batch = "", batch
	res, a := q.run(ctx, p, place{connection: dispatched.connection, queue: dispatched.queue, number: max(number, 1)}, options)
	res = res.waitForLimit(ctx, p, options)

	out := Attempted{Outcome: res.kind.outcome(), Delay: res.delay, Err: res.err, Retryable: res.retry}
	if a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		out.Chained = q.linkValues(append(append([]link(nil), a.prepended...), a.appended...))
		out.AddedToBatch = q.linkValues(a.added)
		out.CancelledBatch = a.cancel
	}

	return out
}

func (q *Queue) linkValues(links []link) []any {
	values := make([]any, len(links))
	for i, l := range links {
		if l.Batch != nil {
			values[i] = q.batched(l.Batch)
		} else {
			values[i] = l.Job.value
		}
	}

	return values
}
