// Package workflow runs durable workflows: multi-step processes that span
// days, such as onboarding a user, which survive sleeps, webhooks, deploys,
// and worker restarts.
//
// A workflow is a struct whose fields are its input, with a Handle method
// that receives the [Run]. Each durable operation is a method on the run:
//
//	func (o OnboardUser) Handle(run *workflow.Run) error {
//		if err := run.Do("send welcome email", o.sendWelcomeEmail); err != nil {
//			return err
//		}
//		if err := run.Sleep(3 * 24 * time.Hour); err != nil {
//			return err
//		}
//		projects, err := run.Step("count projects", o.countProjects)
//		if err != nil || projects > 0 {
//			return err
//		}
//
//		return run.Do("send tips", o.sendTips)
//	}
//
// The application lists its workflows in laravel.Options.Workflows, and a
// handler starts a run with [Start]. Each advance of a run is a queued job:
// the worker calls Handle from the top, returns each operation that the
// run's journal already recorded at once, and does the first operation that
// isn't recorded. When the run must wait for a sleep, a token, or a step's
// retry, the operation suspends it: the operation never returns, the
// advance ends, and a later advance continues from there.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
	"go.laravel.com/str"
)

// A RunID identifies a workflow run. It is a version 7 UUID, so IDs sort in
// the order the runs started. A RunID is a string, so a model may keep one
// in a uuid or string column.
type RunID string

// newRunID returns a new run ID.
func newRunID() RunID {
	return RunID(str.UUID7())
}

// A Status is how far a run, or one of its entries, has come.
type Status string

const (
	// Pending is a run that has started and waits for its first advance,
	// or an entry that hasn't finished.
	Pending Status = "pending"
	// Running is a run that a worker is advancing.
	Running Status = "running"
	// Waiting is a run that sleeps, waits for a token, or waits to try a
	// step again.
	Waiting Status = "waiting"
	// Completed is a run whose Handle returned successfully, or an entry
	// that finished.
	Completed Status = "completed"
	// Failed is a run that returned an error or broke a rule the runtime
	// checks, or a step that ran out of tries.
	Failed Status = "failed"
	// Cancelled is a run that [Cancel] stopped.
	Cancelled Status = "cancelled"
)

// ParseStatus returns the status with the name, such as failed.
func ParseStatus(name string) (Status, error) {
	status := Status(name)
	switch status {
	case Pending, Running, Waiting, Completed, Failed, Cancelled:
		return status, nil
	}

	return "", fmt.Errorf("workflow: %q isn't a status: use pending, running, waiting, completed, failed, or cancelled", name)
}

// Ended reports whether the run has completed, failed, or been cancelled,
// so nothing advances it again.
func (s Status) Ended() bool {
	return s == Completed || s == Failed || s == Cancelled
}

// A Token names what a run waits for, with the type of the value that
// resumes it. A helper that returns the token lets the workflow and the code
// that resumes it agree on both:
//
//	func Decision(expenseID int64) workflow.Token[Decision] {
//		return workflow.Token[Decision](fmt.Sprintf("expenses.%d.decision", expenseID))
//	}
//
// A token is an identifier, not a secret. Its value is the token's string,
// so a model or a workflow struct may keep one.
type Token[T any] string

// Options are a workflow's settings. A workflow type gives them with a
// WorkflowOptions method:
//
//	func (Checkout) WorkflowOptions() workflow.Options {
//		return workflow.Options{Queue: "workflows"}
//	}
type Options struct {
	// Queue is the queue that the run's jobs join, unless its start names
	// another. Empty means the connection's queue.
	Queue string
}

// A Config describes the workflows that [New] builds. The laravel package
// builds it from the application's configuration and options.
type Config struct {
	// Workflows are a value of each workflow type that the application
	// starts, such as workflows.OnboardUser{}.
	Workflows []any
	// Store keeps the runs. Nil keeps them in memory.
	Store Store
	// Logger receives the warnings of steps that will be tried again. Nil
	// means [slog.Default].
	Logger *slog.Logger
}

// Workflows are an application's workflow types and the store that keeps
// their runs. [From] returns the application's.
type Workflows struct {
	store  Store
	byName map[string]*definition
	byType map[reflect.Type]*definition
	logger *slog.Logger
	starts fake.Slot[Recorder]
}

// New returns the workflows that cfg describes. It fails when a workflow
// type is invalid or two share a name.
func New(cfg Config) (*Workflows, error) {
	w := &Workflows{
		store:  cfg.Store,
		byName: map[string]*definition{},
		byType: map[reflect.Type]*definition{},
		logger: cfg.Logger,
	}
	if w.store == nil {
		w.store = NewMemoryStore()
	}
	if w.logger == nil {
		w.logger = slog.Default()
	}

	var errs []error
	for _, workflow := range cfg.Workflows {
		d, err := define(workflow)
		if err != nil {
			errs = append(errs, fmt.Errorf("workflow: %w", err))
			continue
		}
		if other, ok := w.byName[d.name]; ok && other.typ != d.typ {
			errs = append(errs, fmt.Errorf("workflow: %s and %s are both named %s: give one a WorkflowName method", other.typ, d.typ, d.name))
			continue
		}
		w.byName[d.name], w.byType[d.typ] = d, d
	}

	return w, errors.Join(errs...)
}

// From returns the workflows of the application that ctx carries, for what
// the package's functions don't cover, such as reading the store:
//
//	runs, err := workflow.From(ctx).Store().List(ctx, workflow.Filter{Status: workflow.Failed})
//
// It panics when ctx doesn't carry the application.
func From(ctx context.Context) *Workflows {
	return from(ctx, "workflow.From")
}

// from returns the application's workflows, naming function in the panic.
func from(ctx context.Context, function string) *Workflows {
	for _, s := range scope.Get[interface{ Services() []any }](ctx, function).Services() {
		if w, ok := s.(*Workflows); ok {
			return w
		}
	}
	panic(function + " needs an application with workflows, but the application has none: build it with laravel.New")
}

// Store returns the store that keeps the runs.
func (w *Workflows) Store() Store {
	return w.store
}

// Jobs returns a value of each job type that runs workflows, which the
// application's queue must know: the job that advances a run.
func Jobs() []any {
	return []any{advanceJob{}}
}

// A definition is a workflow type: its name, its options, and how to call
// its methods.
type definition struct {
	name    string
	typ     reflect.Type
	options Options
	// handle is a method expression: func(W, *Run) error, or
	// func(W, *Run) (T, error).
	handle reflect.Value
	output bool
	// failed is a method expression func(W, context.Context, error) error,
	// or invalid.
	failed reflect.Value
}

var (
	runType     = reflect.TypeFor[*Run]()
	contextType = reflect.TypeFor[context.Context]()
	errorType   = reflect.TypeFor[error]()
)

// define reads a workflow's methods. A workflow has Handle(run *Run) error
// or Handle(run *Run) (T, error), and may have Failed, WorkflowName, and
// WorkflowOptions.
func define(workflow any) (*definition, error) {
	if workflow == nil {
		return nil, errors.New("a workflow is nil: list a value of each workflow type, such as workflows.OnboardUser{}")
	}
	typ := reflect.TypeOf(workflow)
	d := &definition{typ: typ, name: defaultName(typ)}
	if named, ok := workflow.(interface{ WorkflowName() string }); ok {
		d.name = named.WorkflowName()
	}
	if with, ok := workflow.(interface{ WorkflowOptions() Options }); ok {
		d.options = with.WorkflowOptions()
	}
	if d.name == "" {
		return nil, fmt.Errorf("the workflow %s has an empty WorkflowName", typ)
	}

	handle, ok := typ.MethodByName("Handle")
	if !ok {
		return nil, fmt.Errorf("%s isn't a workflow: give it a method Handle(run *workflow.Run) error", typ)
	}
	ft := handle.Func.Type()
	takesRun := ft.NumIn() == 2 && ft.In(1) == runType
	switch {
	case takesRun && ft.NumOut() == 1 && ft.Out(0) == errorType:
	case takesRun && ft.NumOut() == 2 && ft.Out(1) == errorType:
		d.output = true
	default:
		return nil, fmt.Errorf("the method %s.Handle has the wrong signature: it takes (run *workflow.Run) and returns an error, or a value and an error", typ)
	}
	d.handle = handle.Func

	if failed, ok := typ.MethodByName("Failed"); ok {
		ft := failed.Func.Type()
		if ft.NumIn() != 3 || ft.In(1) != contextType || ft.In(2) != errorType || ft.NumOut() != 1 || ft.Out(0) != errorType {
			return nil, fmt.Errorf("the method %s.Failed has the wrong signature: it takes (ctx context.Context, err error) and returns an error", typ)
		}
		d.failed = failed.Func
	}

	return d, nil
}

// defaultName is the workflow's type with its package path, such as
// app/workflows.OnboardUser.
func defaultName(typ reflect.Type) string {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.PkgPath() == "" {
		return typ.String()
	}

	return typ.PkgPath() + "." + typ.Name()
}

// definitionOf returns the definition of a workflow value's type.
func (w *Workflows) definitionOf(workflow any) (*definition, error) {
	d, ok := w.byType[reflect.TypeOf(workflow)]
	if !ok {
		return nil, fmt.Errorf("workflow: %T isn't a workflow the application knows: add %T{} to laravel.Options.Workflows", workflow, workflow)
	}

	return d, nil
}
