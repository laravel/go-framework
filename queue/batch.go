package queue

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/laravel/go-framework/db"
)

// A Batch is a group of jobs that run in parallel and that you track as
// one, as [Queue.FindBatch] reads it. It encodes as JSON, so a route may
// return it to show the batch's progress.
type Batch struct {
	ID          BatchID    `json:"id"`
	Name        string     `json:"name"`
	TotalJobs   int        `json:"total_jobs"`
	PendingJobs int        `json:"pending_jobs"`
	FailedJobs  int        `json:"failed_jobs"`
	CreatedAt   time.Time  `json:"created_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

// ProcessedJobs counts the jobs that have run and succeeded or were
// skipped.
func (b *Batch) ProcessedJobs() int {
	return b.TotalJobs - b.PendingJobs
}

// Progress is the share of the batch's jobs that have run, from 0 to 100.
func (b *Batch) Progress() int {
	if b.TotalJobs == 0 {
		return 100
	}

	return b.ProcessedJobs() * 100 / b.TotalJobs
}

// MarshalJSON encodes the batch's fields with its processed jobs and its
// progress, so a page that polls the batch needs no arithmetic of its own.
func (b *Batch) MarshalJSON() ([]byte, error) {
	type fields Batch
	return json.Marshal(struct {
		*fields
		ProcessedJobs int `json:"processed_jobs"`
		Progress      int `json:"progress"`
	}{(*fields)(b), b.ProcessedJobs(), b.Progress()})
}

// Finished reports whether every job of the batch has run.
func (b *Batch) Finished() bool { return b.FinishedAt != nil }

// Cancelled reports whether the batch was cancelled, such as when one of
// its jobs failed.
func (b *Batch) Cancelled() bool { return b.CancelledAt != nil }

// A PendingBatch is a batch to dispatch, from [NewBatch] or [Queue.Batch].
type PendingBatch struct {
	q                    *Queue
	jobs                 []any
	name                 string
	then, catch, finally []any
	allowFailures        bool
}

// Batch returns a batch of the jobs on q, as [NewBatch] does on the
// application's queue.
func (q *Queue) Batch(jobs ...any) *PendingBatch {
	return &PendingBatch{q: q, jobs: jobs}
}

// Name returns a copy of the batch with a name, which [Batch] shows.
func (b *PendingBatch) Name(name string) *PendingBatch {
	copied := *b
	copied.name = name

	return &copied
}

// Then returns a copy of the batch that calls the callbacks once every job
// has succeeded. A callback is a value of a type with a method
// Then(ctx context.Context) error, listed in laravel.Options.Jobs. The
// method may also take the batch after ctx, as in
// Then(ctx context.Context, batch *queue.Batch) error, to read its counts.
func (b *PendingBatch) Then(callbacks ...any) *PendingBatch {
	copied := *b
	copied.then = append(append([]any(nil), b.then...), callbacks...)

	return &copied
}

// Catch returns a copy of the batch that calls the callbacks when the
// first job fails for good, with its error. A callback's type has a method
// Catch(ctx context.Context, err error) error, which may also take the
// batch after ctx.
func (b *PendingBatch) Catch(callbacks ...any) *PendingBatch {
	copied := *b
	copied.catch = append(append([]any(nil), b.catch...), callbacks...)

	return &copied
}

// Finally returns a copy of the batch that calls the callbacks once every
// job has run, whether it succeeded, failed, or was skipped. A callback's
// type has a method Finally(ctx context.Context) error, which may also take
// the batch after ctx.
func (b *PendingBatch) Finally(callbacks ...any) *PendingBatch {
	copied := *b
	copied.finally = append(append([]any(nil), b.finally...), callbacks...)

	return &copied
}

// AllowFailures returns a copy of the batch that keeps running after a job
// fails for good, instead of cancelling the rest. Its Then callbacks run
// only once a retry of each failed job succeeds.
func (b *PendingBatch) AllowFailures() *PendingBatch {
	copied := *b
	copied.allowFailures = true

	return &copied
}

// Dispatch stores the batch, dispatches every job, and returns the batch's
// ID.
func (b *PendingBatch) Dispatch(ctx context.Context) (BatchID, error) {
	q := b.q.in(ctx, "a queue.NewBatch dispatch")
	spec, err := b.build(q)
	if err == nil {
		err = q.deduplicates(len(spec.Jobs))
	}
	if err != nil {
		return "", err
	}

	return spec.ID, db.AfterCommit(ctx, func(ctx context.Context) error {
		return q.dispatchBatch(ctx, spec)
	})
}

// batchSpec is a batch as the queue stores it until it's dispatched, such
// as in a chain.
type batchSpec struct {
	ID         BatchID      `json:"id"`
	Name       string       `json:"name,omitempty"`
	Jobs       []chain      `json:"jobs"`
	Options    batchOptions `json:"options"`
	Connection string       `json:"connection,omitempty"`
	Queue      string       `json:"queue,omitempty"`
	Group      string       `json:"group,omitempty"`
}

// batchOptions are kept with the batch's row, for the worker that finishes
// it.
type batchOptions struct {
	Then          []encoded `json:"then,omitempty"`
	Catch         []encoded `json:"catch,omitempty"`
	Finally       []encoded `json:"finally,omitempty"`
	AllowFailures bool      `json:"allow_failures,omitempty"`
	// Next is the chain that continues once the batch has finished, when
	// the batch is a step of a chain.
	Next *chain `json:"next,omitempty"`
}

// build encodes the batch on q, which is b.q bound to a queue.
func (b *PendingBatch) build(q *Queue) (*batchSpec, error) {
	members, err := q.members(b.jobs)
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		for _, l := range member.Jobs {
			if l.Batch != nil {
				return nil, errors.New("queue: a chain in a batch can't hold another batch")
			}
		}
	}
	spec := &batchSpec{
		ID:         BatchID(NewID()),
		Name:       b.name,
		Jobs:       members,
		Options:    batchOptions{AllowFailures: b.allowFailures},
		Connection: q.connection,
		Queue:      q.queue,
		Group:      q.group,
	}
	for _, callbacks := range []struct {
		from   []any
		into   *[]encoded
		method string
	}{{b.then, &spec.Options.Then, "Then"}, {b.catch, &spec.Options.Catch, "Catch"}, {b.finally, &spec.Options.Finally, "Finally"}} {
		for _, callback := range callbacks.from {
			e, err := q.encodeCallback(callback)
			if err != nil {
				return nil, err
			}
			if _, ok := reflect.TypeOf(callback).MethodByName(callbacks.method); !ok {
				return nil, fmt.Errorf("queue: the batch's %s callback %T has no %s method", callbacks.method, callback, callbacks.method)
			}
			*callbacks.into = append(*callbacks.into, e)
		}
	}

	return spec, nil
}

func (s *batchSpec) memberIDs() []string {
	var ids []string
	for _, member := range s.Jobs {
		ids = append(ids, member.memberIDs()...)
	}

	return ids
}

// dispatchBatch stores the batch and dispatches each of its chains.
func (q *Queue) dispatchBatch(ctx context.Context, spec *batchSpec) error {
	if fake, ok := q.shared.fake.Get(); ok {
		fake.RecordBatch(q.batched(spec))
		return nil
	}
	store := q.shared.cfg.Batches
	if store == nil {
		return errNoBatches
	}
	if err := store.create(ctx, spec); err != nil {
		return err
	}
	if len(spec.Jobs) == 0 {
		batch, _, err := store.Find(ctx, spec.ID)
		if err != nil {
			return err
		}
		q.callBatch(ctx, spec.Options.Then, "Then", batch, nil)
		q.callBatch(ctx, spec.Options.Finally, "Finally", batch, nil)

		return q.continueAfter(ctx, spec.Options)
	}
	for _, member := range spec.Jobs {
		member.Connection = cmp.Or(member.Connection, spec.Connection)
		member.Queue = cmp.Or(member.Queue, spec.Queue)
		member.Group = cmp.Or(member.Group, spec.Group)
		if err := q.dispatchChain(ctx, member, spec.ID, 0); err != nil {
			return err
		}
	}

	return nil
}

var errNoBatches = errors.New("queue: batches keep their progress in the database, but the application has none: set DATABASE_URL")

// continueAfter dispatches the chain that follows a finished batch.
func (q *Queue) continueAfter(ctx context.Context, options batchOptions) error {
	if options.Next == nil {
		return nil
	}

	return q.dispatchChain(ctx, *options.Next, "", 0)
}

// callBatch calls each callback's method. A callback isn't queued, so it
// isn't retried: its error is logged.
func (q *Queue) callBatch(ctx context.Context, callbacks []encoded, method string, batch *Batch, err error) {
	for _, callback := range callbacks {
		if callErr := q.callback(ctx, callback, method, batch, err); callErr != nil {
			q.shared.logger.ErrorContext(ctx, callErr.Error(), "callback", callback.Job, "batch", batchIDOf(batch))
		}
	}
}

func (q *Queue) callback(ctx context.Context, callback encoded, method string, batch *Batch, failure error) error {
	d, ok := q.shared.byName[callback.Job]
	if !ok {
		return &UnknownJobError{Job: callback.Job}
	}
	value, err := q.decode(ctx, d, callback.Data)
	if _, missing := errors.AsType[*MissingModelsError](err); missing && !d.failWhenMissingModels {
		q.shared.logger.InfoContext(ctx, "queue: skipped a callback whose models are gone", "callback", callback.Job, "error", err)
		return nil
	}
	if err != nil {
		return err
	}
	switch method {
	case "Then":
		return d.then.call(value, ctx, batch)
	case "Catch":
		return d.catch.call(value, ctx, batch, reflect.ValueOf(&failure).Elem())
	case "Finally":
		return d.finally.call(value, ctx, batch)
	}

	return nil
}

func batchIDOf(b *Batch) BatchID {
	if b == nil {
		return ""
	}

	return b.ID
}

// FindBatch reads the batch with the ID, and reports false when there is
// none.
func (q *Queue) FindBatch(ctx context.Context, id BatchID) (*Batch, bool, error) {
	if q.shared.cfg.Batches == nil {
		return nil, false, errNoBatches
	}

	return q.shared.cfg.Batches.Find(ctx, id)
}

// CancelBatch cancels the batch: its jobs that haven't run yet are
// skipped, and its Then callbacks never run.
func (q *Queue) CancelBatch(ctx context.Context, id BatchID) error {
	if q.shared.cfg.Batches == nil {
		return errNoBatches
	}

	return q.shared.cfg.Batches.cancel(ctx, id)
}

// RetryBatch retries every failed job of the batch, and returns how many
// it retried. A batch that doesn't allow failures was cancelled at its
// first failure, so it can't be retried.
func (q *Queue) RetryBatch(ctx context.Context, id BatchID) (int, error) {
	store, failed := q.shared.cfg.Batches, q.shared.cfg.Failed
	switch {
	case store == nil:
		return 0, errNoBatches
	case failed == nil:
		return 0, errors.New("queue: failed jobs aren't kept, so the batch's failed jobs can't be retried")
	}
	batch, ok, err := store.Find(ctx, id)
	switch {
	case err != nil:
		return 0, err
	case !ok:
		return 0, fmt.Errorf("queue: no batch has the ID %s", id)
	case batch.Cancelled():
		return 0, fmt.Errorf("queue: the batch %s was cancelled, so its jobs can't be retried: dispatch it with AllowFailures to retry its failed jobs", id)
	}
	ids, err := store.failedJobs(ctx, id)
	if err != nil {
		return 0, err
	}
	retried := 0
	for _, jobID := range ids {
		job, ok, err := failed.Find(ctx, jobID)
		if err != nil {
			return retried, err
		}
		if !ok {
			continue
		}
		if err := q.Retry(ctx, job); err != nil {
			return retried, err
		}
		retried++
	}

	return retried, nil
}

// PruneBatches deletes the batches that finished before the time, and
// returns how many it deleted. With unfinished, it also deletes the
// unfinished batches created before the time, and with cancelled, the
// cancelled ones.
func (q *Queue) PruneBatches(ctx context.Context, before time.Time, which Prune) (int64, error) {
	if q.shared.cfg.Batches == nil {
		return 0, errNoBatches
	}

	return q.shared.cfg.Batches.prune(ctx, which, before)
}

// Prune chooses the batches that [Queue.PruneBatches] deletes.
type Prune int

const (
	// PruneFinished deletes batches that finished before the time.
	PruneFinished Prune = iota
	// PruneUnfinished deletes unfinished batches created before the time.
	PruneUnfinished
	// PruneCancelled deletes cancelled batches created before the time.
	PruneCancelled
)
