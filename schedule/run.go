package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/laravel/go-framework/internal/cloud"
	"github.com/laravel/go-framework/internal/querylog"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/internal/values"
)

// Run runs the tasks due in the current minute, and returns how many were
// due and whether any failed, after every task it started has finished.
//
// Due tasks start in the order they were added, and run at the same time,
// except that a [Task.Blocking] task makes the tasks after it wait for
// it. A sub-minute task keeps Run going for the rest of the minute, and
// repeats within it; a repeat that comes due while the previous run is in
// progress is skipped. When ctx ends, Run starts nothing more, and waits
// for the tasks in progress, whose context carries on. It starts no more
// repeats after [Schedule.Interrupt], either. report receives each
// task that ran or failed, as it finishes.
//
// The current minute is the one on the clock of the application that ctx
// carries, so a test that travels in time runs the tasks due then. Repeats
// wait in real time for the rest of that minute.
//
// When a task fails, Run logs the error and still runs the other tasks. It
// doesn't catch up on minutes it missed.
func (s *Schedule) Run(ctx context.Context, report func(Result)) (due int, err error) {
	now := scope.Now(ctx)
	minute := now.Truncate(time.Minute)
	end := time.Now().Add(minute.Add(time.Minute).Sub(now))

	var tasks []*Task
	for _, task := range s.tasks {
		if task.due(minute, s.config.Environment) {
			tasks = append(tasks, task)
		}
	}

	r := &run{schedule: s, minute: minute, report: report, active: map[*Task]bool{}, elections: map[*Task]*election{}}
	work := context.WithoutCancel(ctx)

	interrupt := &interruption{schedule: s}
	if slices.ContainsFunc(tasks, func(task *Task) bool { return task.repeat > 0 }) {
		interrupt.sent(ctx)
	}

	next := map[*Task]time.Time{}
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if task.repeat > 0 {
			next[task] = time.Now().Add(task.repeat)
		}
		r.start(work, task)
	}

	for len(next) > 0 && ctx.Err() == nil {
		at := end
		for _, when := range next {
			if when.Before(at) {
				at = when
			}
		}
		if !at.Before(end) {
			break
		}

		timer := time.NewTimer(min(time.Until(at), interruptPoll))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil || interrupt.sent(ctx) {
			break
		}

		now := time.Now()
		for _, task := range tasks {
			if when, ok := next[task]; ok && !when.After(now) && now.Before(end) && ctx.Err() == nil {
				next[task] = now.Add(task.repeat)
				r.start(work, task)
			}
		}
	}

	r.running.Wait()
	if r.failed {
		err = errors.New("schedule: a scheduled task failed")
	}

	return len(tasks), err
}

const (
	// interruptKey is the cache key of [Schedule.Interrupt]'s signal.
	interruptKey = "laravel:schedule-interrupt"
	// interruptPoll is how often a run with sub-minute tasks checks for
	// the signal.
	interruptPoll = time.Second
)

// Interrupt tells the runs in progress, in every process that shares the
// schedule's cache, to start no more repeats of their sub-minute tasks.
// Each run waits for its tasks in progress, as when its context ends, and
// sees the signal within a second. A run that starts later isn't
// interrupted. The schedule:interrupt command calls Interrupt, such as
// after a deploy, so the runs of the previous build stop repeating.
func (s *Schedule) Interrupt(ctx context.Context) error {
	// The signal outlasts every run that it interrupts.
	return s.config.Cache.Put(ctx, interruptKey, time.Now().Format(time.RFC3339Nano), time.Hour)
}

// An interruption watches for [Schedule.Interrupt]'s signal during one run.
type interruption struct {
	schedule    *Schedule
	read        bool
	startedWith string
}

// sent reports whether a new signal arrived since the first successful
// check.
func (i *interruption) sent(ctx context.Context) bool {
	signal, ok, err := i.schedule.config.Cache.Get[string](querylog.Quiet(ctx), interruptKey)
	switch {
	case err != nil:
		i.schedule.config.Logger.WarnContext(ctx, "The scheduler couldn't read the interrupt signal from the cache", "error", err)

		return false
	case !i.read:
		i.read, i.startedWith = true, signal

		return false
	}

	// A signal that expired or that cache:clear removed doesn't interrupt.
	return ok && signal != i.startedWith
}

// A run is one call of [Schedule.Run].
type run struct {
	schedule *Schedule
	minute   time.Time
	report   func(Result)
	running  sync.WaitGroup

	mu        sync.Mutex
	active    map[*Task]bool
	elections map[*Task]*election
	failed    bool
}

// An election is the outcome of a task's OnOneRunner lock, which the
// task's repeats within the minute share.
type election struct {
	once sync.Mutex
	won  *bool
}

// start runs the task, unless its previous run is still in progress. A
// blocking task finishes before start returns.
func (r *run) start(ctx context.Context, task *Task) {
	r.mu.Lock()
	if r.active[task] {
		r.mu.Unlock()
		return
	}
	r.active[task] = true
	r.mu.Unlock()

	done := make(chan struct{})
	r.running.Go(func() {
		defer close(done)
		failed := r.attempt(ctx, task)

		r.mu.Lock()
		defer r.mu.Unlock()
		r.active[task] = false
		r.failed = r.failed || failed
	})
	if task.blocking {
		<-done
	}
}

// attempt runs the task once, if nothing stops it, and reports whether it
// or a listener failed.
func (r *run) attempt(ctx context.Context, task *Task) (failed bool) {
	if unit := r.schedule.config.Unit; unit != nil {
		ctx = unit(ctx)
	}
	ctx = values.WithEntry(ctx, slog.String("task", task.name))
	info := task.info()
	ctx = cloud.WithTask(ctx, cloud.Task{
		StartedAt: time.Now(), Name: info.Name, Cron: info.Expression, Timezone: info.Timezone,
		RepeatSeconds: int(info.Repeat / time.Second), WithoutOverlapping: task.overlapFor > 0, OnOneServer: info.OnOneRunner,
		Entry: task.run,
	})
	fail := func(result Result) bool {
		r.reportFailure(ctx, result.Err)
		r.emit(ctx, TaskFailed{Result: result})
		if r.report != nil {
			r.report(result)
		}

		return true
	}

	admitted, release, err := r.admit(ctx, task)
	switch {
	case err != nil:
		return fail(Result{Task: info, ExitCode: -1, Err: err})
	case !admitted:
		return r.emit(ctx, TaskSkipped{Task: info})
	}

	failed = r.emit(ctx, TaskStarting{Task: info})
	result := task.execute(ctx, r.schedule.config)
	if err := release(); err != nil && result.Err == nil {
		result.Err = err
	}
	failed = r.emit(ctx, TaskFinished{Result: result}) || failed
	if result.Err != nil {
		return fail(result)
	}
	if r.report != nil {
		r.report(result)
	}

	return failed
}

// reportFailure reports a task's error to the application that ctx carries,
// which logs it, sends it to Laravel Cloud, and passes it to its
// Errors.Report hook. A command or program that exited with a status other
// than 0 is only logged, as is every error when ctx carries no application.
func (r *run) reportFailure(ctx context.Context, err error) {
	app, ok := scope.Find[interface {
		ReportFailure(ctx context.Context, err error, attrs ...any)
	}](ctx)
	if _, exited := errors.AsType[*ExitError](err); exited || !ok {
		r.schedule.config.Logger.ErrorContext(ctx, err.Error())
		return
	}
	if panicked, isPanic := errors.AsType[*PanicError](err); isPanic {
		ctx = cloud.WithStack(ctx, panicked.Stack)
	}
	app.ReportFailure(ctx, err)
}

// admit checks the task's constraints and takes its locks. release
// releases its overlap lock once it has run.
func (r *run) admit(ctx context.Context, task *Task) (admitted bool, release func() error, err error) {
	release = func() error { return nil }
	if ok, err := task.passes(ctx, r.minute); err != nil || !ok {
		return false, release, err
	}

	cache := r.schedule.config.Cache
	if task.overlapFor > 0 {
		lock := cache.Lock(task.lockName()+":overlap", task.overlapFor)
		ok, err := lock.Acquire(ctx)
		if err != nil || !ok {
			return false, release, err
		}
		release = func() error {
			_, err := lock.Release(ctx)

			return err
		}
	}

	if task.onOneRunner {
		won, err := r.elect(ctx, task)
		if err != nil || !won {
			return false, release, errors.Join(err, release())
		}
	}

	return true, release, nil
}

// elect takes the task's lock for the minute, which the first server to
// reach the task wins. The lock outlasts the run, so a server that reaches
// the task late in the minute doesn't run it again.
func (r *run) elect(ctx context.Context, task *Task) (bool, error) {
	r.mu.Lock()
	e := r.elections[task]
	if e == nil {
		e = &election{}
		r.elections[task] = e
	}
	r.mu.Unlock()

	e.once.Lock()
	defer e.once.Unlock()
	if e.won != nil {
		return *e.won, nil
	}
	name := fmt.Sprintf("%s:%d", task.lockName(), r.minute.Unix()/60)
	won, err := r.schedule.config.Cache.Lock(name, time.Hour).Acquire(ctx)
	if err == nil {
		e.won = &won
	}

	return won, err
}

// emit dispatches a scheduler event, and reports whether a listener
// failed. Its error is logged, since nothing waits for it.
func (r *run) emit(ctx context.Context, e any) bool {
	events := r.schedule.config.Events
	if events == nil {
		return false
	}
	if err := events.Dispatch(ctx, e); err != nil {
		r.schedule.config.Logger.ErrorContext(ctx, err.Error(), "event", fmt.Sprintf("%T", e))

		return true
	}

	return false
}

// passes reports whether the task's windows and checks let it run in the
// minute.
func (t *Task) passes(ctx context.Context, minute time.Time) (bool, error) {
	local := minute.In(t.location)
	for _, w := range t.windows {
		if !w.admits(local) {
			return false, nil
		}
	}
	for _, check := range t.when {
		if ok, err := recovered(ctx, check); err != nil || !ok {
			return false, err
		}
	}
	for _, check := range t.skip {
		if skip, err := recovered(ctx, check); err != nil || skip {
			return false, err
		}
	}

	return true, nil
}

// execute runs the task's Before hooks, the task, and its other hooks.
func (t *Task) execute(ctx context.Context, config Config) Result {
	started := time.Now()
	code, err := 0, error(nil)
	for _, before := range t.before {
		if _, err = recovered(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, before(ctx) }); err != nil {
			break
		}
	}
	if err == nil {
		code, err = t.perform(ctx, config)
	}
	if err != nil && code == 0 {
		code = -1
	}

	result := Result{Task: t.info(), ExitCode: code, Err: err, Duration: time.Since(started)}
	if t.output != "" {
		result.Output = config.path(t.output)
	}

	var hookErrs []error
	for _, h := range t.after {
		if !h.on(result.Succeeded()) {
			continue
		}
		if _, err := recovered(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, h.run(ctx, result) }); err != nil {
			config.Logger.ErrorContext(ctx, err.Error())
			hookErrs = append(hookErrs, err)
		}
	}
	if result.Err == nil {
		result.Err = errors.Join(hookErrs...)
	}

	return result
}

// perform runs the task's work, and returns its exit status.
func (t *Task) perform(ctx context.Context, config Config) (int, error) {
	switch t.kind {
	case runFunc:
		_, err := recovered(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, t.run(ctx) })

		return 0, err
	case runJob:
		return 0, config.Dispatch(ctx, t.job)
	}

	output, err := t.openOutput(config)
	if err != nil {
		return -1, err
	}
	var w io.Writer
	switch {
	case output != nil:
		defer output.Close()
		w = output
	case config.Output != nil:
		if fallback := config.Output(); fallback != nil {
			defer fallback.Close()
			w = fallback
		}
	}

	if t.kind == runCommand {
		code, err := config.RunCommand(ctx, append([]string{t.command}, t.args...), w)
		if err == nil && code != 0 {
			err = &ExitError{Code: code}
		}

		return code, err
	}

	var cmd *exec.Cmd
	switch {
	case t.kind == runProgram:
		cmd = exec.Command(t.command, t.args...)
	case runtime.GOOS == "windows":
		cmd = exec.Command("cmd", "/C", t.command)
	default:
		cmd = exec.Command("sh", "-c", t.command)
	}
	cmd.Dir = config.BasePath
	if w != nil {
		cmd.Stdout, cmd.Stderr = w, w
	}
	err = cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode(), &ExitError{Code: exit.ExitCode()}
	}

	return 0, err
}

func (t *Task) openOutput(config Config) (*os.File, error) {
	if t.output == "" {
		return nil, nil
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if t.appendOutput {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}

	return os.OpenFile(config.path(t.output), flags, 0o644)
}

func (c Config) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}

	return filepath.Join(c.BasePath, name)
}

// An ExitError is a scheduled command or program that exited with a status
// other than 0, or that a signal ended, with the status -1.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
	if e.Code < 0 {
		return "schedule: a signal ended the process"
	}

	return fmt.Sprintf("schedule: the process exited with status %d", e.Code)
}

// PanicError is a scheduled function, check, or hook that panicked.
type PanicError struct {
	// Value is what the code panicked with.
	Value any
	// Stack is the stack of the goroutine that panicked.
	Stack []byte
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v", e.Value)
}

// recovered calls fn, and returns a panic in it as a [PanicError].
func recovered[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) (value T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()

	return fn(ctx)
}

// Listed is a task as schedule:list shows it.
type Listed struct {
	TaskInfo
	// Next is when the task runs next, in its time zone. It is zero for a
	// task that doesn't run in the next four years.
	Next time.Time
	// WithoutOverlapping reports whether a run of the task holds a lock
	// that the next run waits for.
	WithoutOverlapping bool
	// Locked reports whether a run of the task holds its overlap lock.
	Locked bool
	// Named reports whether the task was given its name, rather than
	// taking its command line's.
	Named bool
}

// List describes each task with when it runs next after now, and whether
// a run holds its overlap lock.
func (s *Schedule) List(ctx context.Context, now time.Time) ([]Listed, error) {
	listed := make([]Listed, len(s.tasks))
	for i, task := range s.tasks {
		listed[i].TaskInfo = task.info()
		listed[i].Next, _ = task.next(now)
		listed[i].Named = task.named || task.kind == runFunc
		if task.overlapFor > 0 {
			listed[i].WithoutOverlapping = true
			locked, err := s.locked(ctx, task)
			if err != nil {
				return nil, err
			}
			listed[i].Locked = locked
		}
	}

	return listed, nil
}

// ClearLocks releases the overlap locks that runs of the tasks hold, and
// returns the names of the tasks whose locks it released.
func (s *Schedule) ClearLocks(ctx context.Context) ([]string, error) {
	var cleared []string
	for _, task := range s.tasks {
		if task.overlapFor == 0 || slices.Contains(cleared, task.name) {
			continue
		}
		locked, err := s.locked(ctx, task)
		if err != nil {
			return cleared, err
		}
		if !locked {
			continue
		}
		if err := s.config.Cache.Lock(task.lockName()+":overlap", task.overlapFor).ForceRelease(ctx); err != nil {
			return cleared, err
		}
		cleared = append(cleared, task.name)
	}

	return cleared, nil
}

// locked reports whether a run holds the task's overlap lock, by trying to
// take it for a moment.
func (s *Schedule) locked(ctx context.Context, task *Task) (bool, error) {
	probe := s.config.Cache.Lock(task.lockName()+":overlap", time.Second)
	free, err := probe.Acquire(ctx)
	if err != nil || !free {
		return !free && err == nil, err
	}
	_, err = probe.Release(ctx)

	return false, err
}
