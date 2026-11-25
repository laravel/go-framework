package laravel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.laravel.com/event"
	"go.laravel.com/queue"
)

// A Listener is one of the application's event listeners, which
// [Options.Listeners] lists. [Listen], [ListenAtDispatch], and
// [ListenQueued] make one:
//
//	var All = []laravel.Listener{
//		laravel.Listen(SendReceipt),
//	}
type Listener interface {
	listener() event.Listener
}

// dispatched is a listener that the dispatch runs.
type dispatched event.Listener

func (l dispatched) listener() event.Listener {
	return event.Listener(l)
}

// Listen returns a listener that calls handle with each event of type E
// that the application dispatches, such as:
//
//	func SendReceipt(ctx context.Context, e events.OrderPlaced) error {
//		// Email the receipt...
//	}
//
// When E is an interface, handle receives every event that implements it.
// An event dispatched with a context in a transaction waits for the
// commit, as event.Dispatcher.Dispatch describes.
func Listen[E any](handle func(ctx context.Context, event E) error) Listener {
	return dispatched(event.Listen(handle))
}

// ListenAtDispatch returns a listener that runs as soon as its event is
// dispatched, with the dispatch's ctx, rather than after the commit. In a
// transaction, the listener's writes through ctx join it, so they commit
// or roll back with it, and its error fails the dispatch:
//
//	func ReserveStock(ctx context.Context, e events.OrderPlaced) error {
//		return model.Create(ctx, &models.Reservation{OrderID: e.OrderID})
//	}
func ListenAtDispatch[E any](handle func(ctx context.Context, event E) error) Listener {
	return dispatched(event.ListenAtDispatch(handle))
}

// ListenQueued returns a listener that a queue worker runs, rather than
// the dispatch: each event of type E becomes the job that job returns,
// which the application's queue pushes. The job is an ordinary job, with a
// Handle method and, if it likes, JobOptions, Failed, Middleware,
// DebounceID, and JobName, as package queue describes:
//
//	type SendReceipt struct {
//		OrderID int64
//		Email   string
//	}
//
//	func QueueReceipt(e events.OrderPlaced) SendReceipt {
//		return SendReceipt{OrderID: e.OrderID, Email: e.Email}
//	}
//
//	func (j SendReceipt) Handle(ctx context.Context) error {
//		// Email the receipt...
//	}
//
//	var All = []laravel.Listener{
//		laravel.ListenQueued(QueueReceipt),
//	}
//
// The application adds the job's type to its queue's jobs. A job with a
// method ShouldQueue() bool that returns false isn't pushed. Pushing runs
// like any other listener: an event dispatched in a transaction pushes its
// job once the transaction commits, and a rollback drops it. The
// push's error, and on the sync connection the job's, is the listener's
// error.
func ListenQueued[E, J any](job func(event E) J) QueuedListener[E, J] {
	return QueuedListener[E, J]{job: job}
}

// A QueuedListener is a [Listener] whose job a queue worker runs, which
// [ListenQueued] makes.
type QueuedListener[E, J any] struct {
	job        func(event E) J
	connection string
	delay      time.Duration
}

// Connection returns a copy of l that pushes its jobs to the queue
// connection named name, in place of the default connection.
func (l QueuedListener[E, J]) Connection(name string) QueuedListener[E, J] {
	l.connection = name

	return l
}

// Delay returns a copy of l whose jobs wait d before a worker may run
// them.
func (l QueuedListener[E, J]) Delay(d time.Duration) QueuedListener[E, J] {
	l.delay = d

	return l
}

func (l QueuedListener[E, J]) listener() event.Listener {
	return event.Listen(func(ctx context.Context, e E) error {
		j := l.job(e)
		if skip, ok := any(j).(interface{ ShouldQueue() bool }); ok && !skip.ShouldQueue() {
			return nil
		}
		q := queue.From(ctx)
		if l.connection != "" {
			q = q.Connection(l.connection)
		}
		if l.delay > 0 {
			q = q.Delay(l.delay)
		}
		_, err := q.Dispatch(ctx, j)

		return err
	})
}

func (l QueuedListener[E, J]) queued() (job any, connection string) {
	return *new(J), l.connection
}

// queuedListener is a listener that pushes jobs. Its queued method returns
// a value of its job type, which the application's queue must know, and
// the connection it pushes to.
type queuedListener interface {
	queued() (job any, connection string)
}

// bind returns the event listeners that listeners make.
func bind(listeners []Listener) []event.Listener {
	bound := make([]event.Listener, len(listeners))
	for i, l := range listeners {
		bound[i] = l.listener()
	}

	return bound
}

// queuedJobs returns a value of each queued listener's job type.
func queuedJobs(listeners []Listener) []any {
	var jobs []any
	for _, l := range listeners {
		if q, ok := l.(queuedListener); ok {
			job, _ := q.queued()
			jobs = append(jobs, job)
		}
	}

	return jobs
}

// checkListeners reports the connections of queued listeners that the
// queue doesn't have.
func checkListeners(listeners []Listener, q *queue.Queue) error {
	if q == nil {
		return nil
	}
	var errs []error
	for _, l := range listeners {
		listener, ok := l.(queuedListener)
		if !ok {
			continue
		}
		job, connection := listener.queued()
		if connection == "" {
			continue
		}
		if err := q.CheckConnection(connection); err != nil {
			errs = append(errs, fmt.Errorf("laravel: the queued listener %T can't push to the queue connection %q: %w", job, connection, err))
		}
	}

	return errors.Join(errs...)
}
