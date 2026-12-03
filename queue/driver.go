package queue

import (
	"context"
	"time"
)

// Lease is how long a job reservation remains valid without renewal. If a
// worker crashes or stops renewing its reservation, the job becomes available
// to other workers after Lease elapses.
const Lease = 60 * time.Second

// Heartbeat is how often a worker renews the reservation of a running job.
const Heartbeat = 15 * time.Second

// Driver stores queued jobs and leases each one to a single worker at a time.
// The framework provides drivers for SQL databases ([NewDatabaseDriver]),
// Redis, SQS, synchronous execution ([SyncDriver]), and discarding jobs
// ([DiscardDriver]). Register a custom Driver in
// laravel.Options.QueueConnections:
//
//	laravel.Options{
//		QueueConnections: map[string]queue.Connection{
//			"beanstalkd": {Driver: beanstalkd.New("127.0.0.1:11300"), Queue: "default"},
//		},
//	}
//
// A Driver stores opaque payloads without handling retries, timeouts, or
// failed jobs. The worker makes those decisions and settles each job through
// its [Reserved] handle. Reservations last for [Lease] and are renewed every
// [Heartbeat] while a job runs. When a reservation expires, the job becomes
// available again and the next reservation counts as a new attempt.
//
// A Driver may optionally implement [BulkPusher] and [Sizer], and its
// [Reserved] handles may implement [Failer].
type Driver interface {
	// Push stores payload on queue so it becomes available after delay.
	Push(ctx context.Context, queue string, payload []byte, delay time.Duration) error
	// Reserve claims the next available job from the first queue in queues
	// that has one. It returns nil with a nil error if no job is available.
	// Implementations may long-poll for incoming jobs, but must return when
	// ctx is canceled.
	Reserve(ctx context.Context, queues []string) (Reserved, error)
	// Clear deletes all jobs on queue and returns the number of jobs removed.
	Clear(ctx context.Context, queue string) (int64, error)
}

// BulkPusher is an optional [Driver] interface for storing multiple immediate
// jobs in a single round trip. Without it, [Queue.Bulk] pushes each job
// individually.
type BulkPusher interface {
	// PushBulk appends payloads to queue in order so they are immediately
	// available. If an error occurs partway through, earlier payloads may
	// already be stored.
	PushBulk(ctx context.Context, queue string, payloads [][]byte) error
}

// Sizer is an optional [Driver] interface that reports queue depth counts for
// [Queue.Sizes].
type Sizer interface {
	// Sizes returns the current job counts for queue.
	Sizes(ctx context.Context, queue string) (Sizes, error)
}

// Sizes holds the number of jobs on a queue grouped by state.
type Sizes struct {
	// Pending is the number of jobs immediately available to workers,
	// including jobs whose previous reservation expired.
	Pending int64
	// Delayed is the number of jobs waiting for a dispatch or release delay.
	Delayed int64
	// Reserved is the number of jobs currently claimed by workers.
	Reserved int64
	// OldestPending is the dispatch time of the oldest pending job, or the
	// zero [time.Time] if the queue has no pending jobs or the driver does not
	// track timestamps.
	OldestPending time.Time
}

// Total returns the total number of pending, delayed, and reserved jobs.
func (s Sizes) Total() int64 {
	return s.Pending + s.Delayed + s.Reserved
}

// Reserved represents a worker's active reservation on a single queued job. If
// the reservation expires and another worker claims the job, Renew, Delete,
// and Release return false so the worker leaves the job untouched.
type Reserved interface {
	// Queue returns the name of the queue from which the job was reserved.
	Queue() string
	// Payload returns the raw job payload bytes as pushed.
	Payload() []byte
	// Attempts returns how many times this job has been reserved, starting at
	// 1 for the first run. Releases, retries, and expired reservations each
	// increment the count.
	Attempts() int
	// Renew extends the reservation to [Lease] from now and reports whether
	// this worker still owns the job. When it reports false, the worker
	// cancels the running attempt's context with [ErrLeaseLost].
	Renew(ctx context.Context) (bool, error)
	// Delete removes the job from the queue and reports whether this worker
	// still owned it.
	Delete(ctx context.Context) (bool, error)
	// Release returns the job to its queue to become available after delay,
	// preserving its attempt count, and reports whether this worker still
	// owned it.
	Release(ctx context.Context, delay time.Duration) (bool, error)
}

// Failer is an optional interface for [Reserved] jobs whose backend records
// permanently failed jobs itself, such as Laravel Cloud. When implemented, the
// worker calls Fail instead of [Reserved.Delete] and skips recording the job
// in the application's [FailedJobs] table.
type Failer interface {
	// Fail removes the job from the active queue, records the permanent
	// failure with err in the backend, and reports whether this worker still
	// owned the job.
	Fail(ctx context.Context, err error) (bool, error)
}

// remove deletes a job that failed for good with err, and reports whether
// it was still this worker's, and whether its backend kept the failure.
func remove(ctx context.Context, job Reserved, err error) (held, kept bool, removeErr error) {
	if failer, ok := job.(Failer); ok {
		held, removeErr = failer.Fail(ctx, err)
		return held, true, removeErr
	}
	held, removeErr = job.Delete(ctx)

	return held, false, removeErr
}

// Unavailable returns a [Driver] that fails every operation with err. Use it
// for a configured connection whose backend cannot be initialized.
// [Queue.CheckConnection] returns err for that connection.
func Unavailable(err error) Driver {
	return unavailableDriver{err}
}

type unavailableDriver struct{ err error }

func (d unavailableDriver) Push(context.Context, string, []byte, time.Duration) error { return d.err }

func (d unavailableDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, d.err }

func (d unavailableDriver) Clear(context.Context, string) (int64, error) { return 0, d.err }

// discardDriver keeps nothing.
type discardDriver struct{}

func (discardDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (discardDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (discardDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

// syncDriver marks a connection whose jobs run as they're dispatched. The
// queue runs them itself, so its methods are never called with a job.
type syncDriver struct{ discardDriver }
