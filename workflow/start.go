package workflow

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/queue"
)

// A PendingStart chooses where a run's jobs go and how it starts, before
// its Start or StartOnce saves it. Its methods return a copy, so one may be
// shared:
//
//	id, err := workflow.OnConnection("redis").OnQueue("workflows").Delay(time.Hour).Start(ctx, workflows.OnboardUser{UserID: user.ID})
//
// The connection and queue apply for the run's whole life.
type PendingStart struct {
	connection string
	queue      string
	delay      time.Duration
	at         time.Time
	attributes map[string]string
	purge      bool
}

// OnConnection starts a run whose jobs go to the queue connection named
// name.
func OnConnection(name string) *PendingStart { return new(PendingStart).OnConnection(name) }

// OnQueue starts a run whose jobs join the queue named name.
func OnQueue(name string) *PendingStart { return new(PendingStart).OnQueue(name) }

// Delay starts a run that first advances after d.
func Delay(d time.Duration) *PendingStart { return new(PendingStart).Delay(d) }

// DelayUntil starts a run that first advances at t.
func DelayUntil(t time.Time) *PendingStart { return new(PendingStart).DelayUntil(t) }

// Attribute starts a run with a label, as [PendingStart.Attribute] does.
func Attribute(name, value string) *PendingStart { return new(PendingStart).Attribute(name, value) }

// PurgeWhenFinished starts a run whose data is deleted when it finishes,
// as [PendingStart.PurgeWhenFinished] does.
func PurgeWhenFinished() *PendingStart { return new(PendingStart).PurgeWhenFinished() }

func (p *PendingStart) copy() *PendingStart {
	c := *p
	c.attributes = maps.Clone(p.attributes)

	return &c
}

// OnConnection sends the run's jobs to the queue connection named name, in
// place of the default connection.
func (p *PendingStart) OnConnection(name string) *PendingStart {
	c := p.copy()
	c.connection = name

	return c
}

// OnQueue sends the run's jobs to the queue named name, in place of the
// queue that the workflow or the connection chooses.
func (p *PendingStart) OnQueue(name string) *PendingStart {
	c := p.copy()
	c.queue = name

	return c
}

// Delay makes the run first advance after d.
func (p *PendingStart) Delay(d time.Duration) *PendingStart {
	c := p.copy()
	c.delay, c.at = d, time.Time{}

	return c
}

// DelayUntil makes the run first advance at t.
func (p *PendingStart) DelayUntil(t time.Time) *PendingStart {
	c := p.copy()
	c.delay, c.at = 0, t

	return c
}

// Attribute labels the run, such as with its tenant, so
// workflow:list --attribute tenant=acme finds it. The workflow may change
// its labels with [Run.SetAttribute]. Keep values short and free of secrets,
// since the run keeps them for its whole life.
func (p *PendingStart) Attribute(name, value string) *PendingStart {
	c := p.copy()
	if c.attributes == nil {
		c.attributes = map[string]string{}
	}
	c.attributes[name] = value

	return c
}

// PurgeWhenFinished deletes the run's data when it completes, fails, or is
// cancelled: its input and output, and its steps' outputs and errors. The
// run keeps its ID, status, attributes, and its steps' names and times, so
// workflow:list still shows it, but a failed run can't be retried. Use it
// for a run that handles data you must not keep, such as bank details.
func (p *PendingStart) PurgeWhenFinished() *PendingStart {
	c := p.copy()
	c.purge = true

	return c
}

// Start saves a run of workflow and queues its first advance, and returns
// the run's ID, as [Start] does.
func (p *PendingStart) Start(ctx context.Context, workflow any) (RunID, error) {
	started, err := p.start(ctx, "", workflow)

	return started.ID, err
}

// StartOnce starts a run of workflow unless an unfinished run holds key, as
// [StartOnce] does.
func (p *PendingStart) StartOnce(ctx context.Context, key string, workflow any) (Started, error) {
	if key == "" {
		return Started{}, fmt.Errorf("workflow: StartOnce needs a key, such as expenses.42")
	}

	return p.start(ctx, key, workflow)
}

// Start saves a run of workflow, one of the application's workflows, and
// queues its first advance, as dispatching a job does. It returns the run's
// ID:
//
//	id, err := workflow.Start(r, workflows.OnboardUser{UserID: user.ID})
//
// The run captures ctx's context values, such as the active tenant, and
// restores them on every advance. When ctx is in a transaction, the run
// starts once the transaction commits, and not at all when it rolls back.
// It panics when ctx doesn't carry the application.
func Start(ctx context.Context, workflow any) (RunID, error) {
	return new(PendingStart).Start(ctx, workflow)
}

// StartOnce starts a run of workflow unless an unfinished run already holds
// key, such as when a form is submitted twice. A run holds its key until it
// completes, fails, or is cancelled:
//
//	started, err := workflow.StartOnce(r, fmt.Sprintf("expenses.%d", id), workflows.ApproveExpense{ExpenseID: id})
//	if started.Outcome == workflow.StartedExisting {
//		// The expense is already waiting for approval...
//	}
//
// When ctx is in a transaction, the run starts once the transaction
// commits, unless an unfinished run holds the key by then, and StartOnce
// returns [StartedOnCommit].
func StartOnce(ctx context.Context, key string, workflow any) (Started, error) {
	return new(PendingStart).StartOnce(ctx, key, workflow)
}

// Started is what a start did, and the ID of the run it's about.
type Started struct {
	// ID is the new run's, the ID of the run that holds the key, or the ID
	// of the run that starts when the transaction commits.
	ID      RunID        `json:"id"`
	Outcome StartOutcome `json:"outcome"`
}

// A StartOutcome is what [StartOnce] did. Its value is its name, as in
// existing, so logs and JSON show it by name.
type StartOutcome string

const (
	// StartedNew means the start saved a new run and queued its first
	// advance.
	StartedNew StartOutcome = "new"
	// StartedExisting means an unfinished run already held the key, so the
	// start saved nothing.
	StartedExisting StartOutcome = "existing"
	// StartedOnCommit means the start waits for ctx's transaction to
	// commit.
	StartedOnCommit StartOutcome = "on_commit"
)

func (p *PendingStart) start(ctx context.Context, key string, workflow any) (Started, error) {
	w := from(ctx, "workflow.Start")
	run, err := w.newRun(ctx, workflow, p)
	if err != nil {
		return Started{}, err
	}
	run.Unique = key
	if f, ok := w.starts.Get(); ok && f.Records(workflow) {
		return Started{ID: run.ID, Outcome: StartedNew}, db.AfterCommit(ctx, func(context.Context) error {
			f.Record(Recorded{Workflow: workflow, Name: run.Workflow, Connection: run.Connection, Queue: run.Queue, Attributes: run.Attributes, Unique: key, WakeAt: run.WakeAt})
			return nil
		})
	}

	var started Started
	ran := false
	err = db.AfterCommit(ctx, func(ctx context.Context) error {
		ran = true
		existing, err := w.store.Create(ctx, run)
		switch {
		case err != nil:
			return err
		case existing != "":
			started = Started{ID: existing, Outcome: StartedExisting}
			return nil
		}
		started = Started{ID: run.ID, Outcome: StartedNew}

		return w.schedule(ctx, run.ID, run.Connection, run.Queue, run.WakeAt)
	})
	if !ran && err == nil {
		started = Started{ID: run.ID, Outcome: StartedOnCommit}
	}

	return started, err
}

// newRun returns the run that starting workflow saves.
func (w *Workflows) newRun(ctx context.Context, workflow any, p *PendingStart) (NewRun, error) {
	d, err := w.definitionOf(workflow)
	if err != nil {
		return NewRun{}, err
	}
	input, err := json.Marshal(workflow)
	if err != nil {
		return NewRun{}, fmt.Errorf("workflow: the workflow %s couldn't be encoded: %w", d.name, err)
	}
	context, err := encodeContext(ctx)
	if err != nil {
		return NewRun{}, err
	}

	q := queue.From(ctx)
	connection := cmp.Or(p.connection, q.DefaultConnection())
	own, ok := q.QueueOf(connection)
	if !ok {
		return NewRun{}, fmt.Errorf("workflow: the queue connection `%s` isn't defined", connection)
	}
	now := scope.Now(ctx)
	wakeAt := now
	switch {
	case !p.at.IsZero() && p.at.After(now):
		wakeAt = p.at
	case p.delay > 0:
		wakeAt = now.Add(p.delay)
	}

	return NewRun{
		ID:         newRunID(),
		Workflow:   d.name,
		Input:      string(input),
		Context:    context,
		Connection: connection,
		Queue:      cmp.Or(p.queue, d.options.Queue, own, "default"),
		CreatedAt:  now,
		WakeAt:     wakeAt,
		Attributes: maps.Clone(p.attributes),
		Purge:      p.purge,
	}, nil
}

// Save saves a run of workflow without queueing its first advance, and
// returns its ID, for a test that advances the run itself with
// [Workflows.Advance], as workflowtest does.
func (w *Workflows) Save(ctx context.Context, workflow any) (RunID, error) {
	run, err := w.newRun(ctx, workflow, new(PendingStart))
	if err != nil {
		return "", err
	}
	if _, err := w.store.Create(ctx, run); err != nil {
		return "", err
	}

	return run.ID, nil
}

// Resume gives value to the runs that wait for token, with [Run.WaitFor] or
// an [Inbox], and queues their next advance:
//
//	resumed, err := workflow.Resume(r, workflows.Decision(expenseID), workflows.Approved)
//
// The store adds the value to the token's list. When no run waits for the
// token yet, the value stays in the list for the runs that wait later, so a
// webhook that arrives before its run reaches the wait isn't lost, and
// Resume returns [ResumeKept]. A run that has already taken its value, has
// ended, or was cancelled no longer waits, so a second click of a link
// returns ResumeKept too. When ctx is in a transaction, the resume happens
// once the transaction commits, and Resume returns [ResumeOnCommit].
//
// A token is an identifier, not a secret: anyone who can reach the code that
// calls Resume can resume the run, so protect that route with a policy or a
// signed URL.
func Resume[T any](ctx context.Context, token Token[T], value T) (Resumed, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("workflow: the value for the token `%s` couldn't be encoded: %w", token, err)
	}

	return from(ctx, "workflow.Resume").resume(ctx, string(token), string(encoded))
}

// A Resumed is what [Resume] did with its value. Its value is its name, as
// in kept, so logs and JSON show it by name.
type Resumed string

const (
	// ResumeDelivered means a run waiting for the token took the value, and
	// its next advance is queued.
	ResumeDelivered Resumed = "delivered"
	// ResumeKept means no run waits for the token, so the store keeps the
	// value for the first run that waits.
	ResumeKept Resumed = "kept"
	// ResumeOnCommit means the resume waits for ctx's transaction to
	// commit.
	ResumeOnCommit Resumed = "on_commit"
)

func (w *Workflows) resume(ctx context.Context, token, value string) (Resumed, error) {
	resumed := ResumeOnCommit
	err := db.AfterCommit(ctx, func(ctx context.Context) error {
		ids, err := w.store.Resume(ctx, token, value)
		if err != nil {
			return err
		}
		resumed = ResumeKept
		for _, id := range ids {
			record, found, err := w.store.Find(ctx, id)
			if err != nil {
				return err
			}
			if found {
				resumed = ResumeDelivered
				if err := w.schedule(ctx, id, record.Connection, record.Queue, time.Time{}); err != nil {
					return err
				}
			}
		}

		return nil
	})

	return resumed, err
}

// Find returns the run with the ID, with its steps, and false when no run
// has it. [RunInfo] encodes as JSON, so a handler may return it for a
// progress page:
//
//	run, found, err := workflow.Find(r, id)
//	if err != nil {
//		return web.Fail(err)
//	}
//	if !found {
//		return web.Abort(http.StatusNotFound)
//	}
//
//	return web.JSON(run)
func Find(ctx context.Context, id RunID) (RunInfo, bool, error) {
	return from(ctx, "workflow.Find").find(ctx, id)
}

func (w *Workflows) find(ctx context.Context, id RunID) (RunInfo, bool, error) {
	record, found, err := w.store.Find(ctx, id)
	if err != nil || !found {
		return RunInfo{}, false, err
	}
	entries, err := w.store.Entries(ctx, id)
	if err != nil {
		return RunInfo{}, false, err
	}

	return NewRunInfo(record, entries), true, nil
}

// WaitingFor returns the runs that wait for a value of token now, with a
// wait or an inbox, in the order of their IDs, such as to check that the
// signed-in user may decide on the expense a run is for before resuming it.
// Runs that haven't reached their wait yet aren't among them.
func WaitingFor[S ~string](ctx context.Context, token S) ([]RunInfo, error) {
	w := from(ctx, "workflow.WaitingFor")
	ids, err := w.store.Waiting(ctx, string(token))
	if err != nil {
		return nil, err
	}
	var runs []RunInfo
	for _, id := range ids {
		info, found, err := w.find(ctx, id)
		if err != nil {
			return nil, err
		}
		if found {
			runs = append(runs, info)
		}
	}

	return runs, nil
}

// Cancel cancels a run, so nothing advances it again, and dispatches
// [RunCancelled]. A step that is running finishes, but no step starts
// after it. The reason, which may be empty, shows in workflow:show, in
// [RunInfo], and in the event:
//
//	cancelled, err := workflow.Cancel(ctx, id, "the customer closed their account")
//
// It reports false when the run doesn't exist or has already completed,
// failed, or been cancelled.
func Cancel(ctx context.Context, id RunID, reason string) (bool, error) {
	w := from(ctx, "workflow.Cancel")
	cancelled, err := w.store.Cancel(ctx, id, reason, scope.Now(ctx))
	if err != nil || !cancelled {
		return false, err
	}
	record, _, err := w.store.Find(ctx, id)
	if err != nil {
		return true, err
	}
	emit(ctx, RunCancelled{RunID: id, Workflow: record.Workflow, Reason: reason})

	return true, nil
}

// A Recorder records the runs an application starts, in place of saving
// and running them. workflowtest.Fake is one.
type Recorder interface {
	// Records reports whether the recorder takes a run of workflow.
	Records(workflow any) bool
	// Record records a start.
	Record(start Recorded)
}

// Recorded is a start that a [Recorder] recorded.
type Recorded struct {
	// Workflow is the workflow value that was started.
	Workflow   any
	Name       string
	Connection string
	Queue      string
	Attributes map[string]string
	// Unique is the key of StartOnce, or empty.
	Unique string
	WakeAt time.Time
}

// Fake makes r record the runs that the application starts, in place of
// saving and running them, and reports false when it records with another
// recorder already. workflowtest.New installs it.
func (w *Workflows) Fake(r Recorder) bool {
	return w.starts.Set(r)
}
