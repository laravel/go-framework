// Package queue runs slow work in a worker process, as jobs, so that a
// request can respond right away.
//
// A job is a struct whose fields are its data, with a Handle method that
// does the work. The application lists its job types in
// laravel.Options.Jobs, a handler dispatches a job with [Dispatch], and a
// worker started with queue:work runs it:
//
//	_, err := queue.Dispatch(r, jobs.ProcessPodcast{PodcastID: podcast.ID})
//
// A field tagged queue:"model" holds a model, a pointer to one, or a slice
// of them. The queue stores each model's ID, and the worker reads the rows
// again before Handle runs, from the writer of the default database, so it
// finds a row just created even with read replicas. A model in another
// database names its connection, as in queue:"model,connection=reporting",
// and a connection the application doesn't have stops it from starting.
// See [MissingModelsError].
//
// A job's Handle returns nil when it succeeds, an error to fail (and retry,
// if its options allow), or one of [Release], [Delete], and [Fail] to
// choose what happens next.
package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// Config describes the queue that [New] builds. The laravel package builds
// it from the application's configuration and options.
type Config struct {
	// Default names the connection that jobs go to unless their dispatch
	// names another.
	Default string
	// Connections are the queue connections by name.
	Connections map[string]Connection
	// Testing sends every dispatch to the default connection, whichever
	// connection it names, so tests run every job on the default,
	// usually sync, connection.
	Testing bool
	// Jobs are a value of each job and callback type that the queue may
	// store, such as jobs.ProcessPodcast{}.
	Jobs []any
	// Cache keeps the queue's shared state: debounced dispatches, error
	// counts, and the restart and pause signals of queue:restart and
	// queue:pause. Nil keeps it in memory.
	Cache *cache.Cache
	// Failed keeps the jobs that fail for good. Nil keeps none.
	Failed *FailedJobs
	// Batches keeps the progress of job batches. Nil makes every batch
	// fail to dispatch.
	Batches *BatchStore
	// Databases are the database connections that jobs' fields tagged
	// queue:"model" read their rows from, by name, with "" for the default
	// database.
	Databases map[string]*db.DB
	// Logger receives the errors of failed jobs and of the worker. Nil
	// means [slog.Default].
	Logger *slog.Logger
	// Events receives a [JobProcessed] after each run of a job on a
	// worker, and a [JobFailed] after a job that fails for good.
	Events func(ctx context.Context, event any)
	// Unit starts a unit of work for one run of a job, which its
	// middleware and its Failed method share, from the context of the code
	// that runs it, such as one that carries the application. Nil runs
	// every job in that context.
	Unit func(ctx context.Context) context.Context
}

// A Connection is a backend that keeps jobs, and the queue its jobs join by
// default. A driver that holds connections of its own, such as a Redis
// client, implements [io.Closer], and [Queue.Close] closes it.
type Connection struct {
	Driver Driver
	Queue  string
}

// SyncDriver is a connection's driver whose jobs run as they're dispatched,
// in the same process, and whose dispatch returns the job's error.
var SyncDriver Driver = syncDriver{}

// DiscardDriver is a connection's driver that discards every job.
var DiscardDriver Driver = discardDriver{}

// A Queue dispatches jobs. Its methods that choose a connection, a queue,
// or a delay return a copy, so a Queue may be shared. Its
// methods are safe for concurrent use. [From] returns the application's.
type Queue struct {
	// shared is nil for the queue of a [Chain] or [PendingBatch] that a
	// package function started, which dispatches on the queue of the
	// application that its dispatch's ctx carries.
	shared *shared
	settings
}

// settings choose where and when a dispatch's jobs go.
type settings struct {
	connection      string
	queue           string
	delay           time.Duration
	until           time.Time
	group           string
	deduplicationID string
}

type shared struct {
	cfg     Config
	fake    fake.Slot[Recorder]
	byName  map[string]*definition
	byType  map[reflect.Type]*definition
	cache   *cache.Cache
	logger  *slog.Logger
	testing bool
}

// New returns the queue that cfg describes. It fails when a job type is
// invalid, two job types share a name, or the default connection isn't one
// of the connections.
func New(cfg Config) (*Queue, error) {
	s := &shared{
		cfg:     cfg,
		byName:  map[string]*definition{},
		byType:  map[reflect.Type]*definition{},
		cache:   cfg.Cache,
		logger:  cfg.Logger,
		testing: cfg.Testing,
	}
	if s.cache == nil {
		s.cache = cache.New(cache.NewMemoryStore(), "")
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}

	var errs []error
	for _, job := range cfg.Jobs {
		d, err := define(job)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("queue: %w", err))
		case s.byName[d.name] != nil && s.byName[d.name].typ != d.typ:
			errs = append(errs, fmt.Errorf("queue: %s and %s are both named %s: give one a JobName method", s.byName[d.name].typ, d.typ, d.name))
		default:
			s.byName[d.name], s.byType[d.typ] = d, d
		}
		if d != nil && d.models != nil {
			if err := d.models.check(d.name, cfg.Databases); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if _, ok := cfg.Connections[cfg.Default]; !ok {
		errs = append(errs, fmt.Errorf("laravel: QUEUE_CONNECTION is set to %q, which isn't a queue connection: use one of %v", cfg.Default, slices.Sorted(maps.Keys(cfg.Connections))))
	}

	return &Queue{shared: s}, errors.Join(errs...)
}

// Connection returns a copy of the queue that dispatches to the connection
// named name. It panics when there is no such connection, since connection
// names are part of the program.
func (q *Queue) Connection(name string) *Queue {
	s := q.settings
	s.connection = name

	return q.with(s)
}

// with returns a copy of q that dispatches with s. It panics when s names
// a connection that q doesn't have.
func (q *Queue) with(s settings) *Queue {
	if _, ok := q.shared.cfg.Connections[s.connection]; s.connection != "" && !ok {
		panic(fmt.Sprintf("queue: there is no queue connection named %q: add it to config.Queue.Connections", s.connection))
	}
	copied := *q
	copied.settings = s

	return &copied
}

// in returns q, or for the queue of a chain or batch that a package
// function started, the queue of the application that ctx carries, with
// q's settings. function names the exported function that needed it.
func (q *Queue) in(ctx context.Context, function string) *Queue {
	if q.shared != nil {
		return q
	}

	return from(ctx, function).with(q.settings)
}

// adopt returns other, or for the queue of a chain or batch that a package
// function started, q with other's settings, so a chain or batch that's a
// step of another dispatches on its queue.
func (q *Queue) adopt(other *Queue) *Queue {
	if other.shared != nil {
		return other
	}

	return q.with(other.settings)
}

// OnQueue returns a copy of the queue that dispatches to the queue named
// name, in place of the job's own queue and the connection's.
func (q *Queue) OnQueue(name string) *Queue {
	copied := *q
	copied.queue = name

	return &copied
}

// Delay returns a copy of the queue whose jobs wait d before they may run.
// The sync connection runs them straight away.
func (q *Queue) Delay(d time.Duration) *Queue {
	copied := *q
	copied.delay, copied.until = d, time.Time{}

	return &copied
}

// DelayUntil returns a copy of the queue whose jobs wait until t, on the
// application's clock, before they may run, as [Queue.Delay] does.
func (q *Queue) DelayUntil(t time.Time) *Queue {
	copied := *q
	copied.delay, copied.until = 0, t

	return &copied
}

// delayAt returns how long q's jobs wait when they're pushed at the time
// ctx's clock reads.
func (q *Queue) delayAt(ctx context.Context) time.Duration {
	if q.until.IsZero() {
		return q.delay
	}

	return max(q.until.Sub(scope.Now(ctx)), 0)
}

// OnGroup returns a copy of the queue whose jobs join the message group
// named group on an SQS queue, including every job of a chain or batch it
// dispatches. A FIFO queue runs a group's jobs one at a time, in the order
// they were dispatched, and a standard queue shares itself fairly between
// groups. Other drivers ignore the group.
func (q *Queue) OnGroup(group string) *Queue {
	copied := *q
	copied.group = group

	return &copied
}

// DeduplicationID returns a copy of the queue whose job has the
// deduplication ID id on an SQS FIFO queue, which drops a job dispatched
// with the same ID in the next five minutes. Without one, each job gets an
// ID of its own. Other queues ignore it.
//
// The ID names one job: a chain's first job has it, and a bulk dispatch
// or batch of more than one job fails, since a FIFO queue would keep only
// the first of them.
func (q *Queue) DeduplicationID(id string) *Queue {
	copied := *q
	copied.deduplicationID = id

	return &copied
}

// deduplicates fails when q would give its deduplication ID to more than
// one of the jobs it dispatches together.
func (q *Queue) deduplicates(jobs int) error {
	if q.deduplicationID == "" || jobs <= 1 {
		return nil
	}

	return fmt.Errorf("queue: the deduplication ID %s would go to %d jobs, and a FIFO queue keeps only the first: dispatch each job with an ID of its own", q.deduplicationID, jobs)
}

// payload stores the job e, in the message group and with the
// deduplication ID that q gives it.
func (q *Queue) payload(ctx context.Context, e encoded) *payload {
	p := newPayload(ctx, e)
	p.Group, p.DeduplicationID = q.group, q.deduplicationID

	return p
}

// Close closes the drivers of q's connections that implement [io.Closer],
// once each. laravel.App.Close calls it.
func (q *Queue) Close() error {
	var errs []error
	closed := map[io.Closer]bool{}
	for _, name := range slices.Sorted(maps.Keys(q.shared.cfg.Connections)) {
		closer, ok := q.shared.cfg.Connections[name].Driver.(io.Closer)
		if !ok || closed[closer] {
			continue
		}
		closed[closer] = true
		errs = append(errs, closer.Close())
	}

	return errors.Join(errs...)
}

// CheckConnection reports whether the connection named name can take jobs.
// It fails when there's no such connection, or when its driver is
// [Unavailable]. An application checks the connections it routes jobs to
// when it starts, so a missing driver stops it there rather than at the
// first dispatch.
func (q *Queue) CheckConnection(name string) error {
	conn, ok := q.shared.cfg.Connections[name]
	if !ok {
		return fmt.Errorf("queue: there is no queue connection named %q: add it to config.Queue.Connections", name)
	}
	if unavailable, ok := conn.Driver.(unavailableDriver); ok {
		return unavailable.err
	}

	return nil
}

// DefaultConnection names the connection that jobs go to unless they name
// another.
func (q *Queue) DefaultConnection() string {
	return q.shared.cfg.Default
}

// Dispatch pushes the job to its connection and returns its ID. On the sync
// connection, the job runs now and Dispatch returns its error.
//
// A job type with DebounceFor in its options and a DebounceID method waits
// that long, and is removed without running when a later dispatch with the
// same debounce ID is waiting, so only the latest of many quick dispatches
// runs.
func (q *Queue) Dispatch(ctx context.Context, job any) (JobID, error) {
	e, options, err := q.encode(job)
	if err != nil {
		return "", err
	}
	out := q.routed(ctx, e, options)

	return e.ID, db.AfterCommit(ctx, func(ctx context.Context) error {
		return q.send(ctx, out, q.delayAt(ctx))
	})
}

// DispatchSync runs the job now, in this process, as a worker would run it,
// and returns its error.
func (q *Queue) DispatchSync(ctx context.Context, job any) error {
	e, options, err := q.encode(job)
	if err != nil {
		return err
	}
	p := newPayload(ctx, e)
	p.DebounceID = ""
	out := routed{p: p, value: e.value, options: options, connection: "sync", queue: cmp.Or(q.queue, options.Queue, "default")}
	if q.recorded(out, 0) {
		return nil
	}

	return q.runOnce(ctx, out)
}

// Bulk dispatches the jobs in as few requests to the backend as it can,
// and returns their IDs in order. Delayed jobs take a request each, since
// a driver pushes a bulk of jobs without a delay. When a job can't be
// pushed, the jobs before it may be on the queue. To track the jobs
// together, use [Queue.Batch].
func (q *Queue) Bulk(ctx context.Context, jobs ...any) ([]JobID, error) {
	if err := q.deduplicates(len(jobs)); err != nil {
		return nil, err
	}
	all := make([]routed, len(jobs))
	ids := make([]JobID, len(jobs))
	for i, job := range jobs {
		e, options, err := q.encode(job)
		if err != nil {
			return nil, err
		}
		all[i] = q.routed(ctx, e, options)
		ids[i] = e.ID
	}

	return ids, db.AfterCommit(ctx, func(ctx context.Context) error {
		return q.pushAll(ctx, all)
	})
}

// routed is a job ready to send: its payload, the value it was encoded
// from, the value's options, and the connection and queue it goes to.
type routed struct {
	p                 *payload
	value             any
	options           Options
	connection, queue string
}

// routed returns the job e, with options, routed as q's settings choose.
func (q *Queue) routed(ctx context.Context, e encoded, options Options) routed {
	connection, queue := q.routeTo(q.connection, cmp.Or(q.queue, options.Queue))

	return routed{p: q.payload(ctx, e), value: e.value, options: options, connection: connection, queue: queue}
}

// pushAll pushes Bulk's jobs, grouping those of one connection and queue.
func (q *Queue) pushAll(ctx context.Context, all []routed) error {
	delay := q.delayAt(ctx)
	var group [][]byte
	var target [2]string
	flush := func() error {
		if len(group) == 0 {
			return nil
		}
		driver := q.shared.cfg.Connections[target[0]].Driver
		payloads := group
		group = nil
		if bulk, ok := driver.(BulkPusher); ok {
			return bulk.PushBulk(ctx, target[1], payloads)
		}
		for _, payload := range payloads {
			if err := driver.Push(ctx, target[1], payload, 0); err != nil {
				return err
			}
		}

		return nil
	}
	for _, job := range all {
		driver := q.shared.cfg.Connections[job.connection].Driver
		if q.recorded(job, delay) {
			continue
		}
		if job.p.DebounceID != "" || driver == SyncDriver || delay > 0 {
			if err := flush(); err != nil {
				return err
			}
			if err := q.send(ctx, job, delay); err != nil {
				return err
			}
			continue
		}
		if target != [2]string{job.connection, job.queue} {
			if err := flush(); err != nil {
				return err
			}
			target = [2]string{job.connection, job.queue}
		}
		if err := job.p.carry(ctx); err != nil {
			return err
		}
		data, err := job.p.encode()
		if err != nil {
			return err
		}
		group = append(group, data)
	}

	return flush()
}

// Sizes counts the jobs on a connection's queue. It reports false when the
// connection's driver can't count its jobs.
func (q *Queue) Sizes(ctx context.Context, connection, queue string) (Sizes, bool, error) {
	conn, ok := q.shared.cfg.Connections[connection]
	if !ok {
		return Sizes{}, false, fmt.Errorf("queue: there is no queue connection named %q", connection)
	}
	sizer, ok := conn.Driver.(Sizer)
	if !ok {
		return Sizes{}, false, nil
	}
	sizes, err := sizer.Sizes(ctx, cmp.Or(queue, conn.Queue))

	return sizes, err == nil, err
}

// Clear deletes the jobs waiting on a connection's queue, and returns how
// many there were. An empty queue means the connection's queue.
func (q *Queue) Clear(ctx context.Context, connection, queue string) (int64, error) {
	conn, ok := q.shared.cfg.Connections[connection]
	if !ok {
		return 0, fmt.Errorf("queue: there is no queue connection named %q", connection)
	}

	return conn.Driver.Clear(ctx, cmp.Or(queue, conn.Queue))
}

// Delays reports whether the jobs dispatched to the connection named
// connection wait on a queue for a worker, so a delay holds them back,
// rather than running as they're dispatched, as the sync connection's do.
// An empty name means the default connection, and in testing every
// connection's jobs go to the default connection, as a dispatch's do.
func (q *Queue) Delays(connection string) bool {
	connection, _ = q.routeTo(connection, "")

	return q.shared.cfg.Connections[connection].Driver != SyncDriver
}

// QueueOf names the default queue of a connection, and reports whether the
// connection exists.
func (q *Queue) QueueOf(connection string) (string, bool) {
	conn, ok := q.shared.cfg.Connections[connection]

	return cmp.Or(conn.Queue, "default"), ok
}

// Failed returns where failed jobs are kept, or nil when none are.
func (q *Queue) Failed() *FailedJobs {
	return q.shared.cfg.Failed
}

// encode finds the job's type and encodes its data, and returns the job's
// options.
func (q *Queue) encode(job any) (encoded, Options, error) {
	d, err := q.definitionOf(job)
	if err != nil {
		return encoded{}, Options{}, err
	}
	if !d.handle.IsValid() {
		return encoded{}, Options{}, fmt.Errorf("queue: %s is a callback, not a job: give it to a batch's Then, Catch, or Finally, or a chain's Catch", d.typ)
	}
	data, err := d.marshal(job)
	if err != nil {
		return encoded{}, Options{}, fmt.Errorf("queue: the job %s couldn't be encoded: %w", d.name, err)
	}
	e := encoded{ID: JobID(NewID()), Job: d.name, Data: data, value: job}
	options := optionsOf(job)
	if options.DebounceFor > 0 {
		e.DebounceID = d.name
		if d.debounceID != nil {
			e.DebounceID = d.debounceID(job)
		}
	}

	return e, options, nil
}

// encodeCallback encodes a batch's or chain's callback.
func (q *Queue) encodeCallback(callback any) (encoded, error) {
	d, err := q.definitionOf(callback)
	if err != nil {
		return encoded{}, err
	}
	data, err := d.marshal(callback)
	if err != nil {
		return encoded{}, fmt.Errorf("queue: the callback %s couldn't be encoded: %w", d.name, err)
	}

	return encoded{ID: JobID(NewID()), Job: d.name, Data: data, value: callback}, nil
}

func (q *Queue) definitionOf(job any) (*definition, error) {
	d, ok := q.shared.byType[reflect.TypeOf(job)]
	if !ok {
		return nil, fmt.Errorf("queue: %T isn't a job the application knows: add %T{} to laravel.Options.Jobs", job, job)
	}

	return d, nil
}

// options returns the options of the job named name that data stores, as
// JobOptions reports them on the job read back without its models. A job
// that doesn't decode has the zero options, and fails for good when it
// runs.
func (q *Queue) options(name string, data []byte) Options {
	d, ok := q.shared.byName[name]
	if !ok || !d.hasOptions {
		return Options{}
	}
	job, _, err := d.read(data)
	if err != nil {
		return Options{}
	}

	return optionsOf(d.value(job))
}

// routeTo returns the connection a job named for connection goes to, and
// its queue: queue, or else the connection's.
func (q *Queue) routeTo(connection, queue string) (string, string) {
	connection = cmp.Or(connection, q.shared.cfg.Default)
	own := q.shared.cfg.Connections[connection].Queue
	if q.shared.testing {
		connection = q.shared.cfg.Default
	}

	return connection, cmp.Or(queue, own, q.shared.cfg.Connections[connection].Queue, "default")
}

// send pushes the job, or runs it on the sync connection.
func (q *Queue) send(ctx context.Context, job routed, delay time.Duration) error {
	if q.recorded(job, delay) {
		return nil
	}
	p := job.p
	driver := q.shared.cfg.Connections[job.connection].Driver
	if driver == SyncDriver {
		p.DebounceID = ""
		return q.runOnce(ctx, job)
	}
	delay, claim, err := q.claimDebounce(ctx, p, job.options, delay)
	if err != nil {
		return err
	}
	err = p.carry(ctx)
	var data []byte
	if err == nil {
		data, err = p.encode()
	}
	if err == nil {
		err = driver.Push(ctx, job.queue, data, delay)
	}
	if err != nil && claim != nil {
		claim(ctx)
	}

	return err
}
