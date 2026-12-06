package queue

import (
	"context"
	"time"

	"go.laravel.com/internal/scope"
)

// From returns the [*Queue] of the application carried by ctx. Use it for
// operations that do not have package-level helpers, such as inspecting queue
// sizes:
//
//	sizes, ok, err := queue.From(ctx).Sizes(ctx, "redis", "emails")
//
// From panics if ctx does not carry an application scope, such as
// [context.Background].
func From(ctx context.Context) *Queue {
	return from(ctx, "queue.From")
}

// from returns the application's queue. function names the exported
// function that needed it, for the panic.
func from(ctx context.Context, function string) *Queue {
	return scope.Get[interface{ Queue() *Queue }](ctx, function).Queue()
}

// Dispatch pushes job onto the application queue carried by ctx and returns
// its [JobID], matching [Queue.Dispatch]:
//
//	_, err := queue.Dispatch(r, jobs.ProcessPodcast{PodcastID: podcast.ID})
//
// Inside a database transaction, the job is pushed after the outermost
// transaction commits and is discarded if the transaction rolls back. Dispatch
// panics if ctx does not carry an application scope.
func Dispatch(ctx context.Context, job any) (JobID, error) {
	return from(ctx, "queue.Dispatch").Dispatch(ctx, job)
}

// DispatchInTransaction inserts job into the application queue's jobs table
// in the transaction carried by ctx, matching [Queue.DispatchInTransaction].
// It panics if ctx does not carry an application scope.
func DispatchInTransaction(ctx context.Context, job any) (JobID, error) {
	return from(ctx, "queue.DispatchInTransaction").DispatchInTransaction(ctx, job)
}

// DispatchSync runs job immediately in the current process using the
// application queue carried by ctx and returns its error. DispatchSync panics
// if ctx does not carry an application scope.
func DispatchSync(ctx context.Context, job any) error {
	return from(ctx, "queue.DispatchSync").DispatchSync(ctx, job)
}

// Bulk dispatches multiple jobs on the application queue carried by ctx,
// matching [Queue.Bulk]. Bulk panics if ctx does not carry an application
// scope.
func Bulk(ctx context.Context, jobs ...any) ([]JobID, error) {
	return from(ctx, "queue.Bulk").Bulk(ctx, jobs...)
}

// NewChain creates a [Chain] that runs jobs sequentially in order. A step may
// also be a [*PendingBatch] from [NewBatch], in which case the chain continues
// after every job in that batch completes:
//
//	_, err := queue.NewChain(
//		jobs.ProcessPodcast{PodcastID: id},
//		jobs.OptimizePodcast{PodcastID: id},
//		jobs.ReleasePodcast{PodcastID: id},
//	).Dispatch(ctx)
//
// Calling [Chain.Dispatch] uses the application queue carried by ctx.
func NewChain(jobs ...any) *Chain {
	return (&PendingDispatch{}).Chain(jobs...)
}

// NewBatch creates a [*PendingBatch] that runs jobs concurrently and tracks
// their progress together. A job may also be a [*Chain] from [NewChain], whose
// steps run sequentially while other jobs in the batch run in parallel:
//
//	id, err := queue.NewBatch(
//		jobs.ImportCsv{ImportID: id, From: 1, To: 100},
//		jobs.ImportCsv{ImportID: id, From: 101, To: 200},
//	).Name("Import CSV").Then(jobs.ImportFinished{ImportID: id}).Dispatch(ctx)
//
// Calling [PendingBatch.Dispatch] uses the application queue carried by ctx
// and stores batch progress in the job_batches and job_batch_jobs tables on
// the default database.
func NewBatch(jobs ...any) *PendingBatch {
	return (&PendingDispatch{}).Batch(jobs...)
}

// PendingDispatch builds dispatch routing and timing options for the
// application queue carried by ctx. Start a chain with [OnConnection],
// [OnQueue], [Delay], [DelayUntil], [OnGroup], or [DeduplicationID], and
// finish with [PendingDispatch.Dispatch], [PendingDispatch.DispatchInTransaction],
// [PendingDispatch.Bulk], [PendingDispatch.Chain], or [PendingDispatch.Batch]:
//
//	_, err := queue.OnConnection("reports").OnQueue("podcasts").Delay(10*time.Minute).Dispatch(r, job)
//
// Each configuration method returns a new copy.
type PendingDispatch struct {
	settings
}

// OnConnection starts a [*PendingDispatch] targeting the named connection.
// Dispatching panics if the application does not configure that connection.
func OnConnection(name string) *PendingDispatch {
	return (&PendingDispatch{}).OnConnection(name)
}

// OnQueue starts a [*PendingDispatch] targeting the named queue instead of the
// job's or connection's default queue.
func OnQueue(name string) *PendingDispatch {
	return (&PendingDispatch{}).OnQueue(name)
}

// Delay starts a [*PendingDispatch] whose jobs wait d before becoming
// available to workers. Jobs on [SyncDriver] still run immediately.
func Delay(d time.Duration) *PendingDispatch {
	return (&PendingDispatch{}).Delay(d)
}

// DelayUntil starts a [*PendingDispatch] whose jobs wait until t on the
// application's clock before becoming available to workers:
//
//	_, err := queue.DelayUntil(event.StartsAt.Add(-time.Hour)).Dispatch(r, jobs.SendReminder{EventID: event.ID})
//
// If t is in the past, the jobs become available immediately.
func DelayUntil(t time.Time) *PendingDispatch {
	return (&PendingDispatch{}).DelayUntil(t)
}

// OnGroup starts a [*PendingDispatch] whose jobs join the named SQS message
// group, matching [Queue.OnGroup].
func OnGroup(group string) *PendingDispatch {
	return (&PendingDispatch{}).OnGroup(group)
}

// DeduplicationID starts a [*PendingDispatch] that assigns id as the SQS FIFO
// message deduplication ID, matching [Queue.DeduplicationID].
func DeduplicationID(id string) *PendingDispatch {
	return (&PendingDispatch{}).DeduplicationID(id)
}

// OnConnection returns a copy of p targeting the named connection.
func (p *PendingDispatch) OnConnection(name string) *PendingDispatch {
	copied := *p
	copied.connection = name

	return &copied
}

// OnQueue returns a copy of p targeting the named queue.
func (p *PendingDispatch) OnQueue(name string) *PendingDispatch {
	copied := *p
	copied.queue = name

	return &copied
}

// Delay returns a copy of p whose jobs wait d before becoming available.
func (p *PendingDispatch) Delay(d time.Duration) *PendingDispatch {
	copied := *p
	copied.delay, copied.until = d, time.Time{}

	return &copied
}

// DelayUntil returns a copy of p whose jobs wait until t before becoming
// available.
func (p *PendingDispatch) DelayUntil(t time.Time) *PendingDispatch {
	copied := *p
	copied.delay, copied.until = 0, t

	return &copied
}

// OnGroup returns a copy of p whose jobs join the named SQS message group.
func (p *PendingDispatch) OnGroup(group string) *PendingDispatch {
	copied := *p
	copied.group = group

	return &copied
}

// DeduplicationID returns a copy of p with the SQS FIFO message deduplication
// ID set to id.
func (p *PendingDispatch) DeduplicationID(id string) *PendingDispatch {
	copied := *p
	copied.deduplicationID = id

	return &copied
}

// Dispatch pushes job onto the application queue carried by ctx using p's
// routing and timing settings. It panics if ctx does not carry an application
// scope or if p names an unknown connection.
func (p *PendingDispatch) Dispatch(ctx context.Context, job any) (JobID, error) {
	return from(ctx, "queue.Dispatch").with(p.settings).Dispatch(ctx, job)
}

// DispatchInTransaction inserts job into ctx's transaction using p's routing
// and timing settings, matching [Queue.DispatchInTransaction]. It panics if
// ctx does not carry an application scope or p names an unknown connection.
func (p *PendingDispatch) DispatchInTransaction(ctx context.Context, job any) (JobID, error) {
	return from(ctx, "queue.DispatchInTransaction").with(p.settings).DispatchInTransaction(ctx, job)
}

// Bulk dispatches multiple jobs onto the application queue carried by ctx
// using p's routing and timing settings. It panics if ctx does not carry an
// application scope or if p names an unknown connection.
func (p *PendingDispatch) Bulk(ctx context.Context, jobs ...any) ([]JobID, error) {
	return from(ctx, "queue.Bulk").with(p.settings).Bulk(ctx, jobs...)
}

// Chain creates a [Chain] with p's connection and queue applied to every job
// in the chain and p's delay applied to the first job.
func (p *PendingDispatch) Chain(jobs ...any) *Chain {
	return &Chain{q: &Queue{settings: p.settings}, steps: jobs}
}

// Batch creates a [*PendingBatch] with p's connection, queue, delay, and SQS
// settings applied to its jobs.
func (p *PendingDispatch) Batch(jobs ...any) *PendingBatch {
	return &PendingBatch{q: &Queue{settings: p.settings}, jobs: jobs}
}

// FindBatch loads the [Batch] with the given id from the application queue
// carried by ctx, matching [Queue.FindBatch]. It returns false with a nil
// error if no batch has that id:
//
//	batch, ok, err := queue.FindBatch(r, id)
func FindBatch(ctx context.Context, id BatchID) (*Batch, bool, error) {
	return from(ctx, "queue.FindBatch").FindBatch(ctx, id)
}

// CancelBatch cancels the batch with the given id on the application queue
// carried by ctx, matching [Queue.CancelBatch].
func CancelBatch(ctx context.Context, id BatchID) error {
	return from(ctx, "queue.CancelBatch").CancelBatch(ctx, id)
}

// RetryBatch re-dispatches every failed job in the batch with the given id and
// returns how many jobs were retried, matching [Queue.RetryBatch].
func RetryBatch(ctx context.Context, id BatchID) (int, error) {
	return from(ctx, "queue.RetryBatch").RetryBatch(ctx, id)
}

// PruneBatches deletes batches older than before that match which and returns
// the number of deleted batches, matching [Queue.PruneBatches].
func PruneBatches(ctx context.Context, before time.Time, which Prune) (int64, error) {
	return from(ctx, "queue.PruneBatches").PruneBatches(ctx, before, which)
}

// Clear deletes all jobs waiting on the named connection and queue and returns
// the number of removed jobs, matching [Queue.Clear].
func Clear(ctx context.Context, connection, queue string) (int64, error) {
	return from(ctx, "queue.Clear").Clear(ctx, connection, queue)
}

// Retry re-dispatches a permanently failed job onto its original connection
// and queue, matching [Queue.Retry].
func Retry(ctx context.Context, job FailedJob) error {
	return from(ctx, "queue.Retry").Retry(ctx, job)
}
