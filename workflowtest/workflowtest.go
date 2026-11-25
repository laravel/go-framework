// Package workflowtest tests workflows: it fakes their starts, runs them in
// a test, and checks a store against the contract that every workflow store
// keeps.
//
// A [Fake] records the runs that an application starts, without saving or
// running them:
//
//	client := laraveltest.New(t, bootstrap.Options())
//	workflows := workflowtest.New(client)
//
//	client.Post("/register", form).AssertRedirect()
//
//	workflows.AssertStarted(func(w workflows.OnboardUser) bool { return w.UserID == 1 })
//
// [Start] runs a workflow in the test until it completes or suspends, and
// [Run.Advance] advances it again, such as after client.Travel:
//
//	run := workflowtest.Start(client, workflows.OnboardUser{UserID: user.ID})
//	run.AssertSleeping()
//
//	client.Travel(3 * 24 * time.Hour)
//	run.Advance().AssertCompleted()
package workflowtest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/internal/fake"
	"go.laravel.com/workflow"
)

// A Fake holds the runs an application started, in place of saving and
// running them. [New] returns one.
type Fake struct {
	t      testing.TB
	only   []reflect.Type
	except []reflect.Type

	mu      sync.Mutex
	started []workflow.Recorded
}

// An Option selects the workflows a [Fake] records.
type Option func(f *Fake)

// Only records only the runs of the given values' workflow types, such as
// workflowtest.Only(workflows.OnboardUser{}). Others start as usual.
func Only(workflows ...any) Option {
	return func(f *Fake) { f.only = append(f.only, types(workflows)...) }
}

// Except records the runs of every workflow but those of the given values'
// types, which start as usual.
func Except(workflows ...any) Option {
	return func(f *Fake) { f.except = append(f.except, types(workflows)...) }
}

// New returns a fake that fails t when an assertion fails. The application
// that client tests records the runs it starts in place of saving and
// running them. Inside a transaction, a start is recorded once the
// transaction commits.
func New(client interface{ Context() context.Context }, with ...Option) *Fake {
	f := &Fake{}
	for _, option := range with {
		option(f)
	}
	ctx := client.Context()
	f.t = fake.Install(client, "workflowtest.New", "keep the fake that call returned, and assert on it", func(interface{ Services() []any }) bool {
		return workflow.From(ctx).Fake(f)
	})

	return f
}

// Records reports whether f records runs of workflow.
func (f *Fake) Records(workflow any) bool {
	t := reflect.TypeOf(workflow)

	return (len(f.only) == 0 || slices.Contains(f.only, t)) && !slices.Contains(f.except, t)
}

// Record records a start.
func (f *Fake) Record(start workflow.Recorded) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.started = append(f.started, start)
}

// Starts returns every recorded start, in the order the runs started.
func (f *Fake) Starts() []workflow.Recorded {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.started)
}

// Started returns the recorded runs of workflow type W, in the order they
// started.
func (f *Fake) Started[W any]() []W {
	var started []W
	for _, start := range f.Starts() {
		if w, ok := start.Workflow.(W); ok {
			started = append(started, w)
		}
	}

	return started
}

// AssertStarted asserts that a run of workflow type W started, and that
// every match, when there are any, accepts it:
//
//	workflows.AssertStarted[workflows.OnboardUser]()
//	workflows.AssertStarted(func(w workflows.OnboardUser) bool { return w.UserID == 1 })
func (f *Fake) AssertStarted[W any](match ...func(W) bool) {
	f.t.Helper()

	started := f.Started[W]()
	if len(matching(started, match)) > 0 {
		return
	}
	if len(match) > 0 && len(started) > 0 {
		f.t.Errorf("workflowtest: expected a run of %s that matches, but none of the %d started matches", name[W](), len(started))
		return
	}
	f.t.Errorf("workflowtest: expected a run of %s to start, but none did. Started: %s", name[W](), f.names())
}

// AssertStartedTimes asserts that times runs of workflow type W started.
func (f *Fake) AssertStartedTimes[W any](times int) {
	f.t.Helper()

	if started := len(f.Started[W]()); started != times {
		f.t.Errorf("workflowtest: expected %d runs of %s to start, but %d did. Started: %s", times, name[W](), started, f.names())
	}
}

// AssertNotStarted asserts that no run of workflow type W started, or,
// with match, that none did that every match accepts.
func (f *Fake) AssertNotStarted[W any](match ...func(W) bool) {
	f.t.Helper()

	if found := len(matching(f.Started[W](), match)); found > 0 {
		f.t.Errorf("workflowtest: expected no run of %s to start, but %d did", name[W](), found)
	}
}

// AssertNothingStarted asserts that no run started.
func (f *Fake) AssertNothingStarted() {
	f.t.Helper()

	if len(f.Starts()) > 0 {
		f.t.Errorf("workflowtest: expected no runs to start. Started: %s", f.names())
	}
}

func (f *Fake) names() string {
	starts := f.Starts()
	if len(starts) == 0 {
		return "nothing"
	}
	names := make([]string, len(starts))
	for i, start := range starts {
		names[i] = fmt.Sprintf("%s on %s:%s", start.Name, start.Connection, start.Queue)
	}

	return strings.Join(names, ", ")
}

func matching[W any](started []W, match []func(W) bool) []W {
	return slices.DeleteFunc(started, func(w W) bool {
		return slices.ContainsFunc(match, func(m func(W) bool) bool { return !m(w) })
	})
}

func name[W any]() string {
	return reflect.TypeFor[W]().String()
}

func types(values []any) []reflect.Type {
	t := make([]reflect.Type, len(values))
	for i, v := range values {
		t[i] = reflect.TypeOf(v)
	}

	return t
}

// A RunOption changes how [Start] runs a workflow, as [WithStep] does.
type RunOption func(r *Run)

// WithStep records output as the output of the step named name, in place
// of running the step, so a test needs no fake of the service the step
// calls:
//
//	run := workflowtest.Start(client, workflows.Checkout{OrderID: 1}, workflowtest.WithStep("charge card", Receipt{ID: "re_1"}))
//
// The step records as completed after 0 tries, so
// run.AssertStepTries("charge card", 0) checks that the test's output was
// used.
func WithStep(name string, output any) RunOption {
	return func(r *Run) {
		encoded, err := json.Marshal(output)
		if err != nil {
			r.t.Fatalf("workflowtest: the output of the step %q doesn't encode as JSON: %v", name, err)
		}
		r.replacements[name] = string(encoded)
	}
}

// A Run is a workflow run in a test, which [Start] returns. Its assertions
// read the run as it was after its last advance.
type Run struct {
	t            testing.TB
	client       interface{ Context() context.Context }
	id           workflow.RunID
	replacements map[string]string
	info         workflow.RunInfo
	found        bool
}

// Start saves a run of workflow, one of the application's workflows, and
// advances it until it completes or suspends, as a worker would.
func Start(client interface{ Context() context.Context }, w any, options ...RunOption) *Run {
	ctx := client.Context()
	t := fake.Test(ctx, "workflowtest.Start")
	t.Helper()

	r := &Run{t: t, client: client, replacements: map[string]string{}}
	for _, option := range options {
		option(r)
	}
	id, err := workflow.From(ctx).Save(ctx, w)
	if err != nil {
		t.Fatalf("workflowtest: the run couldn't be saved: %v", err)
	}
	r.id = id

	return r.Advance()
}

// ID returns the run's ID.
func (r *Run) ID() workflow.RunID {
	return r.id
}

// Info returns the run as it was after its last advance.
func (r *Run) Info() workflow.RunInfo {
	return r.info
}

// Advance advances the run once, as a worker that wakes it does, such as
// after client.Travel moved the time past a sleep, and returns r.
func (r *Run) Advance() *Run {
	r.t.Helper()

	ctx := r.client.Context()
	w := workflow.From(ctx)
	if err := w.Advance(ctx, r.id, r.replacements); err != nil {
		r.t.Fatalf("workflowtest: the run couldn't advance: %v", err)
	}
	info, found, err := workflow.Find(ctx, r.id)
	if err != nil {
		r.t.Fatalf("workflowtest: the run couldn't be read: %v", err)
	}
	r.info, r.found = info, found

	return r
}

// Resume gives value to the token, as workflow.Resume does, and advances
// the run, for a run that waits for the token or reads its inbox. Call it
// once for each message of an inbox, in order.
func (r *Run) Resume[T any](token workflow.Token[T], value T) *Run {
	r.t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		r.t.Fatalf("workflowtest: the value for the token %q doesn't encode as JSON: %v", token, err)
	}
	ctx := r.client.Context()
	if _, err := workflow.From(ctx).Store().Resume(ctx, string(token), string(encoded)); err != nil {
		r.t.Fatalf("workflowtest: the token %q couldn't be resumed: %v", token, err)
	}

	return r.Advance()
}

func (r *Run) read() workflow.RunInfo {
	r.t.Helper()

	if !r.found {
		r.t.Fatalf("workflowtest: the run %s is gone from its store", r.id)
	}

	return r.info
}

// String describes the run, its status and its steps, as the assertions'
// failures show it.
func (r *Run) String() string {
	info := r.info
	if !r.found {
		return fmt.Sprintf("run %s is gone from its store", r.id)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "run %s of %s is %s", info.ID, info.Workflow, info.Status)
	if info.Error != "" {
		fmt.Fprintf(&b, ": %s", info.Error)
	}
	for _, step := range info.Steps {
		fmt.Fprintf(&b, "\n  %s %q %s", step.Kind, step.Name, step.Status)
		if step.Kind == workflow.KindStep {
			fmt.Fprintf(&b, " after %d tries", step.Tries)
		}
		if step.Error != "" {
			fmt.Fprintf(&b, ": %s", step.Error)
		}
	}

	return b.String()
}

// AssertCompleted asserts that the workflow returned without an error.
func (r *Run) AssertCompleted() *Run {
	r.t.Helper()

	if r.read().Status != workflow.Completed {
		r.t.Errorf("workflowtest: the run didn't complete\n%s", r)
	}

	return r
}

// AssertCompletedWith asserts that the workflow returned expected, compared
// as JSON.
func (r *Run) AssertCompletedWith(expected any) *Run {
	r.t.Helper()

	info := r.read()
	if info.Status != workflow.Completed {
		r.t.Errorf("workflowtest: the run didn't complete\n%s", r)
		return r
	}
	want, err := json.Marshal(expected)
	if err != nil {
		r.t.Fatalf("workflowtest: the expected output doesn't encode as JSON: %v", err)
	}
	if got := canonical(info.Output); got != canonical(want) {
		r.t.Errorf("workflowtest: the run returned %s, want %s", got, canonical(want))
	}

	return r
}

func canonical(value jsontext.Value) string {
	v := slices.Clone(value)
	if err := v.Canonicalize(); err != nil {
		return string(value)
	}

	return string(v)
}

// AssertFailed asserts that the run failed.
func (r *Run) AssertFailed() *Run {
	r.t.Helper()

	if r.read().Status != workflow.Failed {
		r.t.Errorf("workflowtest: the run didn't fail\n%s", r)
	}

	return r
}

// AssertFailedWith asserts that the run failed with an error that contains
// message.
func (r *Run) AssertFailedWith(message string) *Run {
	r.t.Helper()

	info := r.read()
	if info.Status != workflow.Failed {
		r.t.Errorf("workflowtest: the run didn't fail\n%s", r)
		return r
	}
	if !strings.Contains(info.Error, message) {
		r.t.Errorf("workflowtest: the run failed with %q, which doesn't contain %q", info.Error, message)
	}

	return r
}

// AssertCancelled asserts that the run was cancelled.
func (r *Run) AssertCancelled() *Run {
	r.t.Helper()

	if r.read().Status != workflow.Cancelled {
		r.t.Errorf("workflowtest: the run wasn't cancelled\n%s", r)
	}

	return r
}

// AssertSleeping asserts that the run waits for a sleep to end.
func (r *Run) AssertSleeping() *Run {
	r.t.Helper()

	info := r.read()
	sleeping := info.Status == workflow.Waiting && slices.ContainsFunc(info.Steps, func(s workflow.StepInfo) bool {
		return s.Kind == workflow.KindSleep && s.Status == workflow.Pending
	})
	if !sleeping {
		r.t.Errorf("workflowtest: the run isn't sleeping\n%s", r)
	}

	return r
}

// AssertWaitingFor asserts that the run waits for the token, with a wait or
// an inbox. The token is a string or a workflow.Token.
func (r *Run) AssertWaitingFor[S ~string](token S) *Run {
	r.t.Helper()

	info := r.read()
	if info.Status != workflow.Waiting || !slices.Contains(info.WaitingFor(), string(token)) {
		r.t.Errorf("workflowtest: the run isn't waiting for %q\n%s", token, r)
	}

	return r
}

// AssertRetrying asserts that the step named name failed and waits to be
// tried again.
func (r *Run) AssertRetrying(name string) *Run {
	r.t.Helper()

	info := r.read()
	step, ok := info.Step(workflow.KindStep, name)
	if info.Status != workflow.Waiting || !ok || step.Status != workflow.Pending {
		r.t.Errorf("workflowtest: the step %q isn't waiting to be tried again\n%s", name, r)
	}

	return r
}

// AssertStepRan asserts that the step named name completed.
func (r *Run) AssertStepRan(name string) *Run {
	r.t.Helper()

	if step, ok := r.read().Step(workflow.KindStep, name); !ok || step.Status != workflow.Completed {
		r.t.Errorf("workflowtest: the step %q didn't complete\n%s", name, r)
	}

	return r
}

// AssertStepNotRan asserts that the run never reached the step named name.
func (r *Run) AssertStepNotRan(name string) *Run {
	r.t.Helper()

	if _, ok := r.read().Step(workflow.KindStep, name); ok {
		r.t.Errorf("workflowtest: the step %q was tried\n%s", name, r)
	}

	return r
}

// AssertStepTries asserts that the step named name was tried tries times.
// A step whose output [WithStep] replaced was tried 0 times.
func (r *Run) AssertStepTries(name string, tries int) *Run {
	r.t.Helper()

	step, ok := r.read().Step(workflow.KindStep, name)
	switch {
	case !ok:
		r.t.Errorf("workflowtest: the step %q wasn't tried\n%s", name, r)
	case step.Tries != tries:
		r.t.Errorf("workflowtest: the step %q was tried %d times, want %d\n%s", name, step.Tries, tries, r)
	}

	return r
}
