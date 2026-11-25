package workflow

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/internal/telemetry"
)

const (
	// defaultTries is how many times a step runs before it fails for good,
	// unless it sets [Tries].
	defaultTries = 3
	// inboxReads is how many times a run may read one inbox, since every
	// read replays on every advance.
	inboxReads = 1000
)

// defaultBackoff is how long a step waits before each retry, unless it sets
// [Backoff]. The last wait repeats.
var defaultBackoff = []time.Duration{10 * time.Second, time.Minute}

// A Run is one advance of a workflow run, which the workflow's Handle
// receives. Every durable operation is a method of the run: [Run.Step],
// [Run.Do], [Run.Go], [Run.Sleep], [Run.SleepUntil], [Run.WaitFor],
// [Run.WaitWithin], and [Run.Inbox].
//
// Each advance calls Handle from the top. An operation that the run's
// journal already recorded returns its recorded result at once, and the
// first operation that isn't recorded does its work. When the run must wait
// for a sleep, a token, or a step's retry, the operation suspends the run:
// it never returns, the advance ends, and a later advance continues from
// there. Code after a suspending operation doesn't run in that advance, and
// deferred functions do.
//
// A Run is a [context.Context] that carries the application, and the
// context values the run started with, so Handle may pass it where a ctx is
// needed, as in services.From(run). Do I/O inside steps, which receive a
// ctx of their own.
type Run struct {
	context.Context

	id           RunID
	workflow     string
	startedAt    time.Time
	store        Store
	logger       *slog.Logger
	replacements map[string]string

	// tasks are the goroutines that [Run.Go] started.
	tasks sync.WaitGroup

	mu      sync.Mutex
	journal map[entryKey]Entry
	// reached are the operations this advance has reached, to catch a name
	// used twice.
	reached map[entryKey]bool
	// sleeps and tokens number the unnamed sleeps and the generated tokens
	// in the order the advance reaches them.
	sleeps, tokens int
	// outstanding counts the tasks that [Run.Go] started and nothing has
	// waited for, while which numbering an operation could change on a
	// replay.
	outstanding int
	// suspended is set once an operation suspended the run, and wakeAt is
	// the earliest time such an operation has something to do.
	suspended  bool
	wakeAt     time.Time
	ending     *ending
	attributes map[string]string
}

type entryKey struct {
	kind Kind
	name string
}

// An ending is why an advance ends however Handle goes on.
type ending struct {
	kind endingKind
	err  error
}

type endingKind int

const (
	// broken means the run broke a rule the runtime checks, or its journal
	// doesn't decode: it fails.
	broken endingKind = iota + 1
	// storeFailed means the store couldn't be read or written: the advance
	// fails, and the queue retries it.
	storeFailed
	// cancelled means the run was cancelled while it advanced.
	cancelled
)

var errCancelled = errors.New("the workflow run was cancelled")

func newRun(ctx context.Context, w *Workflows, record RunRecord, entries []Entry, replacements map[string]string) *Run {
	journal := make(map[entryKey]Entry, len(entries))
	for _, entry := range entries {
		journal[entryKey{entry.Kind, entry.Name}] = entry
	}
	attributes := maps.Clone(record.Attributes)
	if attributes == nil {
		attributes = map[string]string{}
	}

	return &Run{
		Context:      ctx,
		id:           record.ID,
		workflow:     record.Workflow,
		startedAt:    record.CreatedAt,
		store:        w.store,
		logger:       w.logger,
		replacements: replacements,
		journal:      journal,
		reached:      map[entryKey]bool{},
		attributes:   attributes,
	}
}

// ID returns the run's ID, which is the same in every advance, so with a
// step's name it makes a stable idempotency key.
func (r *Run) ID() RunID {
	return r.id
}

// StartedAt returns when the run started, which is the same in every
// advance.
func (r *Run) StartedAt() time.Time {
	return r.startedAt
}

// Attributes returns the run's labels, from its start and
// [Run.SetAttribute].
func (r *Run) Attributes() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return maps.Clone(r.attributes)
}

// SetAttribute labels the run, such as with the phase it has reached, which
// workflow:list --attribute finds runs by and workflow:show shows. When the
// same name is set twice, the last value wins:
//
//	run.SetAttribute("phase", "shipping")
//
// The run saves its attributes when the advance ends, whether it suspends,
// completes, or fails. A replay sets each attribute again in the same
// order, so it ends with the same values and writes nothing.
func (r *Run) SetAttribute(name, value string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.attributes[name] = value
}

// now returns the time on the application's clock, which journal entries
// use, so a test can move it.
func (r *Run) now() time.Time {
	return scope.Now(r.Context)
}

// A StepOption changes how a step runs, such as with [Tries].
type StepOption func(o *stepOptions)

type stepOptions struct {
	tries   int
	backoff []time.Duration
	timeout time.Duration
}

// Tries sets how many times a step may run, which is at least 1 and
// defaults to 3.
func Tries(tries int) StepOption {
	return func(o *stepOptions) { o.tries = max(tries, 1) }
}

// Backoff sets how long a step waits before each retry, in order. The last
// wait repeats once the list runs out. The default is 10 seconds, then a
// minute.
func Backoff(waits ...time.Duration) StepOption {
	return func(o *stepOptions) { o.backoff = waits }
}

// Timeout sets how long one try of a step may run. The work's ctx ends
// then, and the try fails.
func Timeout(timeout time.Duration) StepOption {
	return func(o *stepOptions) { o.timeout = timeout }
}

// Step runs work once and records what it returns under name, which must be
// unique within the run. On later advances, Step returns the recorded value
// without running work:
//
//	receipt, err := run.Step("charge card", o.chargeCard, workflow.Tries(5), workflow.Timeout(30*time.Second))
//
// The value goes through JSON on every advance, the first one included, so
// T must survive encoding to JSON and back.
//
// A step that fails runs again, for up to three tries: it waits 10 seconds
// before the second try and a minute before the third, unless its error
// comes from [RetryAfter] or [RetryAt]. The run suspends while it waits, so
// no worker is held. A panic in work counts as a failed try. A step that
// returns a [Fatal] error, or runs out of tries, fails with a
// [*StepFailedError], on that advance and on every later one, so code that
// branches on it takes the same branch in each replay.
func (r *Run) Step[T any](name string, work func(ctx context.Context) (T, error), options ...StepOption) (T, error) {
	recorded, found, err := r.reach(KindStep, name)
	if err != nil {
		var value T
		return value, err
	}

	return runStep(r, name, recorded, found, work, options)
}

// runStep runs a step that the run has reached, and decodes its value.
func runStep[T any](r *Run, name string, recorded Entry, found bool, work func(ctx context.Context) (T, error), options []StepOption) (T, error) {
	var value T
	output, err := r.step(name, recorded, found, func(ctx context.Context) (any, error) { return work(ctx) }, options)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal([]byte(output), &value); err != nil {
		return value, r.end(broken, fmt.Errorf("the step `%s` of the workflow %s recorded a value that doesn't decode as %s: %w", name, r.workflow, reflect.TypeFor[T](), err))
	}

	return value, nil
}

// Do runs work once, as [Run.Step] does, for a step that returns nothing
// but an error:
//
//	if err := run.Do("send welcome email", o.sendWelcomeEmail); err != nil {
//		return err
//	}
func (r *Run) Do(name string, work func(ctx context.Context) error, options ...StepOption) error {
	recorded, found, err := r.reach(KindStep, name)
	if err != nil {
		return err
	}
	_, err = r.step(name, recorded, found, func(ctx context.Context) (any, error) { return nil, work(ctx) }, options)

	return err
}

// step runs a step that the run has reached, with what the journal holds
// for it, and returns its value, as JSON.
func (r *Run) step(name string, recorded Entry, found bool, work func(ctx context.Context) (any, error), options []StepOption) (string, error) {
	o := stepOptions{tries: defaultTries, backoff: defaultBackoff}
	for _, option := range options {
		option(&o)
	}

	tried := 0
	if found {
		switch recorded.Status {
		case Completed:
			return cmp.Or(recorded.Output, "null"), nil
		case Failed:
			return "", &StepFailedError{Step: name, Err: recorded.Error}
		}
		if recorded.WakeAt.After(r.now()) {
			r.suspend(recorded.WakeAt)
		}
		tried = recorded.Tries
	}

	entry := Entry{Kind: KindStep, Name: name, Status: Completed, Tries: tried + 1, StartedAt: r.now()}
	if found {
		entry.StartedAt = recorded.StartedAt
	}
	var output string
	var failure error
	if replacement, ok := r.replacements[name]; ok {
		output, entry.Tries = replacement, tried
	} else {
		output, failure = r.attempt(name, entry.Tries, o.timeout, work)
	}

	if failure == nil {
		entry.Output, entry.FinishedAt = output, r.now()
		if err := r.record(entry); err != nil {
			return "", err
		}

		return output, nil
	}

	entry.Error = failure.Error()
	if _, fatal := errors.AsType[*fatalError](failure); fatal || entry.Tries >= o.tries {
		entry.Status, entry.FinishedAt = Failed, r.now()
		if err := r.record(entry); err != nil {
			return "", err
		}

		return "", &StepFailedError{Step: name, Err: entry.Error}
	}

	wakeAt := r.now().Add(backoffAfter(o.backoff, entry.Tries))
	if retry, ok := errors.AsType[*retryError](failure); ok {
		wakeAt = retry.at
		if wakeAt.IsZero() {
			wakeAt = r.now().Add(retry.after)
		}
	}
	r.logger.WarnContext(r, "a workflow step failed and will be tried again", "run", string(r.id), "workflow", r.workflow, "step", name, "try", entry.Tries, "error", entry.Error)
	entry.Status, entry.WakeAt = Pending, wakeAt
	if err := r.record(entry); err != nil {
		return "", err
	}
	r.suspend(wakeAt)

	return "", nil
}

// backoffAfter returns the wait before the retry after tries tries: the
// last wait repeats once the list runs out.
func backoffAfter(backoff []time.Duration, tries int) time.Duration {
	if len(backoff) == 0 {
		return 0
	}

	return backoff[min(max(tries-1, 0), len(backoff)-1)]
}

// attempt tries a step's work once, within its timeout, and returns its
// value as JSON. A panic in the work counts as a failed try.
func (r *Run) attempt(name string, number int, timeout time.Duration, work func(ctx context.Context) (any, error)) (output string, err error) {
	ctx := context.WithValue(r.Context, attemptKey{}, Attempt{Key: string(r.id) + ":" + name, Step: name, Number: number})
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	if tracer := telemetry.Child(ctx); tracer != nil {
		var span trace.Span
		ctx, span = tracer.Start(ctx, "step "+name, trace.WithAttributes(
			attribute.String("workflow.run", string(r.id)),
			attribute.String("workflow.name", r.workflow),
			attribute.String("workflow.step", name),
			attribute.Int("workflow.try", number),
		))
		defer func() { telemetry.End(span, err) }()
	}

	type result struct {
		value any
		err   error
	}
	done := make(chan result, 1)
	go func() {
		returned := false
		defer func() {
			if returned {
				return
			}
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("the step panicked: %v", p)}
				return
			}
			done <- result{err: errors.New("the step's work exited without returning")}
		}()
		value, err := work(ctx)
		returned = true
		done <- result{value, err}
	}()

	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	var res result
	select {
	case res = <-done:
	case <-expired:
		return "", fmt.Errorf("the step ran longer than its timeout of %s", timeout)
	}
	if res.err != nil {
		return "", res.err
	}

	encoded, encodeErr := json.Marshal(res.value)
	if encodeErr != nil {
		return "", Fatal(fmt.Errorf("the step returned a value that doesn't encode as JSON: %w", encodeErr))
	}

	return string(encoded), nil
}

// An Attempt is a try of a step whose work is running, which [CurrentStep]
// returns.
type Attempt struct {
	// Key is the same on every try of the step, and differs between steps
	// and runs: the run's ID and the step's name, as in
	// 0193b1a2-…:charge card. Pass it as an API's idempotency key, so a try
	// that runs again after a crash doesn't repeat the call.
	Key string
	// Step is the step's name.
	Step string
	// Number is the try's number, counting from 1.
	Number int
}

type attemptKey struct{}

// CurrentStep returns the try of the step whose work ctx belongs to, with a
// stable key to pass as an idempotency key:
//
//	func (o Checkout) chargeCard(ctx context.Context) (Receipt, error) {
//		return payments.Charge(ctx, o.OrderID, workflow.CurrentStep(ctx).Key)
//	}
//
// It panics when ctx isn't a step's, such as the run in Handle itself.
func CurrentStep(ctx context.Context) Attempt {
	attempt, ok := ctx.Value(attemptKey{}).(Attempt)
	if !ok {
		panic("workflow.CurrentStep needs the ctx that a step's work receives, but ctx isn't one: call it inside the work of run.Step")
	}

	return attempt
}

// Fatal marks a step's error as final, so the step fails without another
// try, such as for a card the bank declined:
//
//	receipt, err := gateway.Charge(ctx, o.OrderID)
//	if errors.Is(err, gateway.ErrDeclined) {
//		return Receipt{}, workflow.Fatal(err)
//	}
func Fatal(err error) error {
	return &fatalError{err}
}

type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

// RetryAfter marks a step's error with how long to wait before the step's
// next try, in place of its backoff, such as when an API's rate limit says
// when to come back. The failed try still counts toward the step's tries:
//
//	if response.Status() == http.StatusTooManyRequests {
//		return workflow.RetryAfter(time.Minute, errors.New("the CRM is busy"))
//	}
func RetryAfter(wait time.Duration, err error) error {
	return &retryError{err: err, after: wait}
}

// RetryAt marks a step's error with when to try the step again, as
// [RetryAfter] does.
func RetryAt(at time.Time, err error) error {
	return &retryError{err: err, at: at}
}

type retryError struct {
	err   error
	at    time.Time
	after time.Duration
}

func (e *retryError) Error() string { return e.err.Error() }
func (e *retryError) Unwrap() error { return e.err }

// A StepFailedError is the error of a step that failed for good, because it
// ran out of tries or returned a [Fatal] error. The step returns it on the
// advance where it fails and on every later one:
//
//	flight, err := run.Step("book flight", o.bookFlight)
//	if err != nil {
//		return err
//	}
//	if err := run.Do("book hotel", o.bookHotel); err != nil {
//		if err := run.Do("cancel flight", o.cancelFlight(flight)); err != nil {
//			return err
//		}
//
//		return err
//	}
type StepFailedError struct {
	// Step is the step's name.
	Step string
	// Err is the error message of the step's last try.
	Err string
}

func (e *StepFailedError) Error() string {
	return fmt.Sprintf("the step `%s` failed: %s", e.Step, e.Err)
}

// A Task is a step that [Run.Go] runs alongside the run's other steps.
type Task[T any] struct {
	run       *Run
	done      chan struct{}
	waited    sync.Once
	value     T
	err       error
	suspended bool
}

// Go runs a step as [Run.Step] does, in its own goroutine, so several steps
// run at the same time. Wait returns what the step returned:
//
//	projects := run.Go("count projects", o.countProjects)
//	teammates := run.Go("count teammates", o.countTeammates)
//
//	p, err := projects.Wait()
//	if err != nil {
//		return err
//	}
//	t, err := teammates.Wait()
//
// When one of the steps suspends the run, such as to wait before a retry,
// the others finish their tries first, and their results are kept for the
// next advance. Wait for every task, since a sleep without a name, or a
// generated token, while a task is outstanding fails the run.
func (r *Run) Go[T any](name string, work func(ctx context.Context) (T, error), options ...StepOption) *Task[T] {
	task := &Task[T]{run: r, done: make(chan struct{})}
	// Reach the step before its goroutine starts, so a sibling that
	// suspends the run first doesn't stop it from running.
	recorded, found, err := r.reach(KindStep, name)
	r.mu.Lock()
	r.outstanding++
	r.mu.Unlock()
	if err != nil {
		task.err = err
		close(task.done)
		return task
	}

	r.tasks.Add(1)
	go func() {
		defer r.tasks.Done()
		finished := false
		defer func() {
			task.suspended = !finished
			close(task.done)
		}()
		task.value, task.err = runStep(r, name, recorded, found, work, options)
		finished = true
	}()

	return task
}

// Wait waits for the task's step and returns what it returned. When the
// step suspended the run, Wait suspends it too, and doesn't return.
func (t *Task[T]) Wait() (T, error) {
	<-t.done
	t.waited.Do(func() {
		t.run.mu.Lock()
		t.run.outstanding--
		t.run.mu.Unlock()
	})
	if t.suspended {
		runtime.Goexit()
	}

	return t.value, t.err
}

// A SleepOption changes a sleep, as [Named] does.
type SleepOption func(name *string)

// Named names a sleep, so workflow:show lists it by name, in place of its
// number, such as sleep 2:
//
//	err := run.Sleep(time.Hour, workflow.Named("trial grace period"))
func Named(name string) SleepOption {
	return func(n *string) { *n = name }
}

// Sleep suspends the run for d, such as 3 * 24 * time.Hour. No worker
// holds the run while it sleeps. The run numbers its sleeps in the order
// it reaches them, and [Named] names one.
func (r *Run) Sleep(d time.Duration, options ...SleepOption) error {
	return r.sleep(func(now time.Time) time.Time { return now.Add(d) }, options)
}

// SleepUntil suspends the run until t, such as the end of a trial.
func (r *Run) SleepUntil(t time.Time, options ...SleepOption) error {
	return r.sleep(func(time.Time) time.Time { return t }, options)
}

func (r *Run) sleep(until func(now time.Time) time.Time, options []SleepOption) error {
	var name string
	for _, option := range options {
		option(&name)
	}
	if name == "" {
		r.mu.Lock()
		if r.outstanding > 0 {
			err := r.endLocked(broken, fmt.Errorf("the workflow %s sleeps without a name while a task is outstanding: name the sleep, as in run.Sleep(d, workflow.Named(\"..\")), or wait for the task first", r.workflow))
			r.mu.Unlock()
			return err
		}
		r.sleeps++
		name = fmt.Sprintf("sleep %d", r.sleeps)
		r.mu.Unlock()
	}

	recorded, found, err := r.reach(KindSleep, name)
	if err != nil {
		return err
	}
	if found && recorded.Status == Completed {
		return nil
	}

	now := r.now()
	entry := Entry{Kind: KindSleep, Name: name, Status: Pending, StartedAt: now, WakeAt: until(now)}
	if found {
		entry.StartedAt, entry.WakeAt = recorded.StartedAt, recorded.WakeAt
	} else if err := r.record(entry); err != nil {
		return err
	}
	if entry.WakeAt.After(now) {
		r.suspend(entry.WakeAt)
	}

	entry.Status, entry.FinishedAt = Completed, r.now()

	return r.record(entry)
}

// WaitFor suspends the run until [Resume] gives the token a value, then
// returns the value:
//
//	decision, err := run.WaitFor(Decision(o.ExpenseID))
//
// A run waits for each token once. A resume that arrives before the run
// reaches the wait is kept, and the wait returns it at once.
func (r *Run) WaitFor[T any](token Token[T]) (T, error) {
	value, ok, err := receive[T](r, KindWait, string(token), string(token), 1, 0)
	if err == nil && !ok {
		err = r.end(broken, fmt.Errorf("the wait for `%s` of the workflow %s has no timeout, but timed out: give it the timeout it had, with run.WaitWithin", token, r.workflow))
	}

	return value, err
}

// WaitWithin waits for the token as [Run.WaitFor] does, for at most
// timeout. It reports false when the time passes before a resume:
//
//	decision, decided, err := run.WaitWithin(Decision(o.ExpenseID), 3*24*time.Hour)
func (r *Run) WaitWithin[T any](token Token[T], timeout time.Duration) (T, bool, error) {
	return receive[T](r, KindWait, string(token), string(token), 1, timeout)
}

// NewToken returns a token that the run generates, for a wait or an inbox
// that needs no token of your own, such as one that only resume URLs reach:
//
//	decision := workflow.NewToken[Decision](run)
//
// The token is the run's ID and a number, so every advance generates the
// same tokens in the same order. A new wait before an existing one changes
// the existing wait's token, so a URL that a run in progress already sent
// no longer reaches it; give such waits a token of your own. Generating a
// token while a task from [Run.Go] is outstanding fails the run, since the
// order could change on a replay.
func NewToken[T any](r *Run) Token[T] {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.outstanding > 0 {
		_ = r.endLocked(broken, fmt.Errorf("the workflow %s generates a token while a task is outstanding: wait for the task first", r.workflow))
	}
	r.tokens++

	return Token[T](fmt.Sprintf("%s.%d", r.id, r.tokens))
}

// wait waits for the number-th value of the token, as JSON, and reports
// false once timeout has passed.
func (r *Run) wait(kind Kind, name, token string, number int, timeout time.Duration) (string, bool, error) {
	recorded, found, err := r.reach(kind, name)
	if err != nil {
		return "", false, err
	}
	if found && recorded.Status == Completed {
		return recorded.Output, recorded.Output != "", nil
	}

	now := r.now()
	entry := Entry{Kind: kind, Name: name, Status: Pending, StartedAt: now}
	if timeout > 0 {
		entry.WakeAt = now.Add(timeout)
	}
	if found {
		entry.StartedAt, entry.WakeAt = recorded.StartedAt, recorded.WakeAt
	} else if err := r.record(entry); err != nil {
		return "", false, err
	}

	value, ok, err := r.store.Wait(r, r.id, token, number)
	if err != nil {
		return "", false, r.end(storeFailed, err)
	}
	if !ok {
		if entry.WakeAt.IsZero() || entry.WakeAt.After(r.now()) {
			r.suspend(entry.WakeAt)
		}
		if err := r.store.StopWaiting(r, r.id, token); err != nil {
			return "", false, r.end(storeFailed, err)
		}
	}

	entry.Status, entry.Output, entry.FinishedAt = Completed, value, r.now()
	if err := r.record(entry); err != nil {
		return "", false, err
	}

	return value, ok, nil
}

// receive waits as wait does, and decodes the value as T.
func receive[T any](r *Run, kind Kind, name, token string, number int, timeout time.Duration) (T, bool, error) {
	var value T
	output, ok, err := r.wait(kind, name, token, number, timeout)
	if err != nil || !ok {
		return value, false, err
	}
	if err := json.Unmarshal([]byte(output), &value); err != nil {
		return value, true, fmt.Errorf("the value resumed for the token `%s` of the workflow %s doesn't decode as %s: %w", token, r.workflow, reflect.TypeFor[T](), err)
	}

	return value, true, nil
}

// An Inbox is a token that takes many values, which [Run.Inbox] opens.
// Read its values in the order they arrived with [Inbox.Next].
type Inbox[T any] struct {
	run   *Run
	token Token[T]
	// reads counts the reads, and received those that returned a value
	// rather than timing out.
	reads, received int
}

// Inbox opens an inbox for the token: a wait that takes many values, such
// as votes, replies, or webhook deliveries. [Resume] adds a value to it:
//
//	votes := run.Inbox(Votes(o.ExpenseID))
//	for {
//		vote, ok, err := votes.NextWithin(5 * 24 * time.Hour)
//		if err != nil || !ok {
//			return Expired, err
//		}
//		// ...
//	}
//
// The inbox also returns values that arrived before the run reached it, and
// every run that reads a token reads all of the token's values. A run may
// read one inbox at most 1,000 times.
func (r *Run) Inbox[T any](token Token[T]) *Inbox[T] {
	return &Inbox[T]{run: r, token: token}
}

// Next suspends the run until the inbox's next value arrives, and returns
// it. The run records each read as the token and the read's number, as in
// expenses.7.votes #2.
func (i *Inbox[T]) Next() (T, error) {
	name, number := i.next()
	value, ok, err := receive[T](i.run, KindInbox, name, string(i.token), number, 0)
	if err == nil && !ok {
		err = i.run.end(broken, fmt.Errorf("the inbox read `%s` of the workflow %s has no timeout, but timed out: give it the timeout it had, with NextWithin", name, i.run.workflow))
	}

	return value, err
}

// NextWithin waits for the inbox's next value as [Inbox.Next] does, for at
// most timeout, and reports false when the time passes first. A value that
// arrives after a read timed out goes to the next read.
func (i *Inbox[T]) NextWithin(timeout time.Duration) (T, bool, error) {
	name, number := i.next()

	return receive[T](i.run, KindInbox, name, string(i.token), number, timeout)
}

// next returns the journal name of the next read, and the number of the
// token's value it reads.
func (i *Inbox[T]) next() (string, int) {
	r := i.run
	r.mu.Lock()
	defer r.mu.Unlock()

	if i.reads > 0 {
		previous := r.journal[entryKey{KindInbox, readName(string(i.token), i.reads)}]
		if previous.Status == Completed && previous.Output != "" {
			i.received++
		}
	}
	i.reads++
	if i.reads > inboxReads {
		_ = r.endLocked(broken, fmt.Errorf("the workflow %s reads the inbox `%s` more than %d times: hand a long conversation to a new run", r.workflow, i.token, inboxReads))
	}

	return readName(string(i.token), i.reads), i.received + 1
}

// readName is the journal name of an inbox's read-th read.
func readName(token string, read int) string {
	return fmt.Sprintf("%s #%d", token, read)
}

// reach checks an operation's name and returns what the journal holds for
// it. It fails the run when the name was already used. Once the run has
// suspended or its advance must end, no operation starts: reach ends the
// goroutine.
func (r *Run) reach(kind Kind, name string) (Entry, bool, error) {
	r.mu.Lock()
	if r.ending != nil || r.suspended {
		r.mu.Unlock()
		runtime.Goexit()
	}
	key := entryKey{kind, name}
	if r.reached[key] {
		var what string
		switch kind {
		case KindStep:
			what = fmt.Sprintf("the step `%s` runs twice: give each step its own name", name)
		case KindSleep:
			what = fmt.Sprintf("the sleep `%s` is reached twice: give each sleep its own name", name)
		case KindWait:
			what = fmt.Sprintf("the token `%s` is waited for twice: give each wait its own token", name)
		default:
			what = fmt.Sprintf("the inbox read `%s` is reached twice: read each token's inbox once", name)
		}
		err := r.endLocked(broken, fmt.Errorf("the workflow %s %s", r.workflow, what))
		r.mu.Unlock()
		return Entry{}, false, err
	}
	r.reached[key] = true
	entry, found := r.journal[key]
	r.mu.Unlock()

	return entry, found, nil
}

// record saves an entry. It ends the advance when the store fails or the
// run was cancelled.
func (r *Run) record(entry Entry) error {
	saved, err := r.store.Record(r, r.id, entry)
	switch {
	case err != nil:
		return r.end(storeFailed, err)
	case !saved:
		return r.end(cancelled, errCancelled)
	}

	r.mu.Lock()
	r.journal[entryKey{entry.Kind, entry.Name}] = entry
	r.mu.Unlock()

	return nil
}

// suspend suspends the run until wakeAt, or until a resume when it's the
// zero time, and ends the goroutine.
func (r *Run) suspend(wakeAt time.Time) {
	r.mu.Lock()
	r.suspended = true
	if !wakeAt.IsZero() && (r.wakeAt.IsZero() || wakeAt.Before(r.wakeAt)) {
		r.wakeAt = wakeAt
	}
	r.mu.Unlock()

	runtime.Goexit()
}

// end ends the advance as kind says, unless it already ends, and returns
// err for Handle to see.
func (r *Run) end(kind endingKind, err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.endLocked(kind, err)
}

func (r *Run) endLocked(kind endingKind, err error) error {
	if r.ending == nil {
		r.ending = &ending{kind, err}
	}

	return err
}
