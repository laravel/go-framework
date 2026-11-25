package queue

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/laravel/go-framework/str"
)

// A JobID identifies one dispatch of a job, across its runs. It is a
// version 7 UUID, so IDs sort in the order the jobs were dispatched.
type JobID string

// A BatchID identifies a [Batch].
type BatchID string

// NewID returns a version 7 UUID, as job and batch IDs are: 48 bits of
// Unix milliseconds, then random bits, with the version and variant set.
func NewID() string {
	return str.UUID7()
}

// Options are a job's retry, timeout, and routing settings. A job type
// gives them with a JobOptions method:
//
//	func (ProcessPodcast) JobOptions() queue.Options {
//		return queue.Options{Queue: "podcasts", Tries: 3, Backoff: []time.Duration{10 * time.Second, time.Minute}}
//	}
//
// The worker calls JobOptions on the job it reads from the queue, so a
// change to the method also changes the jobs already on the queue, and two
// values of one type may have different options, such as from a field:
//
//	func (j RunAction) JobOptions() queue.Options { return j.Options }
type Options struct {
	// Queue is the queue the job joins, unless its dispatch names another.
	// Empty means the connection's queue.
	Queue string
	// Tries is how many times the job may run, releases included. Zero
	// means 1.
	Tries int
	// Backoff is how long to wait before each retry. Each retry takes the
	// next wait, and the last one repeats. Empty means no wait.
	Backoff []time.Duration
	// Timeout is how long one run may take, middleware included. Zero
	// means 60 seconds.
	Timeout time.Duration
	// RetryFor is how long after its dispatch the job may keep running
	// again. It replaces Tries.
	RetryFor time.Duration
	// MaxErrors is how many runs may fail, apart from Tries. Zero means no
	// limit besides Tries. The worker counts errors in the cache.
	MaxErrors int
	// DebounceFor makes each dispatch wait this long before it may run, and
	// removes it without running it when a later dispatch with the same
	// debounce ID is waiting. See [Queue.Dispatch].
	DebounceFor time.Duration
	// MaxWait runs a debounced dispatch without waiting once the oldest
	// waiting dispatch is this old.
	MaxWait time.Duration
	// FailWhenMissingModels fails the job for good with a
	// [*MissingModelsError] when the row of a field tagged queue:"model" is
	// gone. Without it, the worker deletes the job without running it, its
	// chain ends there, and its batch counts it as skipped.
	FailWhenMissingModels bool
}

// optionsJSON is Options as a job's payload holds them, with each length
// of time as a string such as "1m30s", since JSON has no duration type.
type optionsJSON struct {
	Queue                 string   `json:"queue,omitzero"`
	Tries                 int      `json:"tries,omitzero"`
	Backoff               []string `json:"backoff,omitzero"`
	Timeout               string   `json:"timeout,omitzero"`
	RetryFor              string   `json:"retry_for,omitzero"`
	MaxErrors             int      `json:"max_errors,omitzero"`
	DebounceFor           string   `json:"debounce_for,omitzero"`
	MaxWait               string   `json:"max_wait,omitzero"`
	FailWhenMissingModels bool     `json:"fail_when_missing_models,omitzero"`
}

// MarshalJSON encodes the options for a job that carries them in a field.
func (o Options) MarshalJSON() ([]byte, error) {
	duration := func(d time.Duration) string {
		if d == 0 {
			return ""
		}
		return d.String()
	}
	backoff := make([]string, len(o.Backoff))
	for i, wait := range o.Backoff {
		backoff[i] = wait.String()
	}

	return json.Marshal(optionsJSON{
		Queue: o.Queue, Tries: o.Tries, Backoff: backoff, Timeout: duration(o.Timeout), RetryFor: duration(o.RetryFor),
		MaxErrors: o.MaxErrors, DebounceFor: duration(o.DebounceFor), MaxWait: duration(o.MaxWait),
		FailWhenMissingModels: o.FailWhenMissingModels,
	})
}

// UnmarshalJSON decodes options that [Options.MarshalJSON] encoded.
func (o *Options) UnmarshalJSON(data []byte) error {
	var in optionsJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	var errs []error
	duration := func(s string) time.Duration {
		if s == "" {
			return 0
		}
		d, err := time.ParseDuration(s)
		errs = append(errs, err)
		return d
	}
	*o = Options{
		Queue: in.Queue, Tries: in.Tries, Timeout: duration(in.Timeout), RetryFor: duration(in.RetryFor),
		MaxErrors: in.MaxErrors, DebounceFor: duration(in.DebounceFor), MaxWait: duration(in.MaxWait),
		FailWhenMissingModels: in.FailWhenMissingModels,
	}
	for _, wait := range in.Backoff {
		o.Backoff = append(o.Backoff, duration(wait))
	}

	return errors.Join(errs...)
}

const (
	defaultTimeout = 60 * time.Second
	payloadVersion = 1
)

// tries is how many runs the options allow.
func (o Options) tries() int {
	return max(o.Tries, 1)
}

func (o Options) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}

	return defaultTimeout
}

// backoff returns the wait before the run after attempt.
func (o Options) backoff(attempt int) time.Duration {
	if len(o.Backoff) == 0 {
		return 0
	}

	return o.Backoff[min(max(attempt-1, 0), len(o.Backoff)-1)]
}

// A Middleware wraps code around a job's Handle, such as a rate limit. It
// calls next to run the rest of the job, and may return [Release],
// [Delete], or [Fail] in place of running it:
//
//	func MailRateLimit(ctx context.Context, next func(ctx context.Context) error) error {
//		if _, err := rate.Attempt(ctx, "mail", rate.PerSecond(14)); err != nil {
//			return err
//		}
//
//		return next(ctx)
//	}
//
// A job lists its middleware in a method Middleware() []queue.Middleware,
// which the worker calls on the job it read from the queue. They run in
// that order, the first outermost.
//
// When a job or its middleware returns a *rate.TooManyAttemptsError, or another
// error that responds with 429 Too Many Requests and a Retry-After header,
// the worker releases the job until the limit allows it, as [Release]
// would. It fails the job for good when that wait runs past the job's
// RetryFor.
type Middleware func(ctx context.Context, next func(ctx context.Context) error) error

// A definition is a job or callback type that the queue may store: how to
// find it by name, and how to call its methods.
type definition struct {
	name string
	typ  reflect.Type
	// hasOptions reports whether the type has a JobOptions method.
	hasOptions bool

	handle     reflect.Value  // func(ctx) error, a method expression
	failed     reflect.Value  // func(ctx, error) error
	then       callbackMethod // func(ctx[, *Batch]) error
	catch      callbackMethod // func(ctx[, *Batch], error) error
	finally    callbackMethod // func(ctx[, *Batch]) error
	middleware reflect.Value  // func() []Middleware
	debounceID func(job any) string
	// models are the job's fields tagged queue:"model", or nil.
	models *jobModels
	// failWhenMissingModels is a callback's FailWhenMissingModels option,
	// which its JobOptions method gives. A job's options travel in its
	// payload instead.
	failWhenMissingModels bool
}

var (
	contextType    = reflect.TypeFor[context.Context]()
	middlewareType = reflect.TypeFor[[]Middleware]()
	errorType      = reflect.TypeFor[error]()
	batchType      = reflect.TypeFor[*Batch]()
)

// define reads a job's methods. A job has Handle(ctx) error, and may
// have Failed, Middleware, DebounceID, JobOptions, and JobName. A callback
// has one or more of Then, Catch, and Finally.
func define(job any) (*definition, error) {
	if job == nil {
		return nil, errors.New("a job is nil: list a value of each job type, such as jobs.ProcessPodcast{}")
	}
	typ := reflect.TypeOf(job)
	d := &definition{typ: typ, name: defaultName(typ)}
	if named, ok := job.(interface{ JobName() string }); ok {
		d.name = named.JobName()
	}
	_, d.hasOptions = job.(interface{ JobOptions() Options })
	options := optionsOf(job)
	d.failWhenMissingModels = options.FailWhenMissingModels
	if _, ok := job.(interface{ DebounceID() string }); ok {
		d.debounceID = func(job any) string { return job.(interface{ DebounceID() string }).DebounceID() }
	}

	var errs []error
	// method returns the method named name, which takes ctx and then the
	// params of one of the forms, and the index of the form it takes.
	method := func(name string, forms ...[]reflect.Type) (reflect.Value, int) {
		m, ok := typ.MethodByName(name)
		if !ok {
			return reflect.Value{}, 0
		}
		ft := m.Func.Type()
		for i, params := range forms {
			want := append([]reflect.Type{typ, contextType}, params...)
			matches := ft.NumIn() == len(want) && ft.NumOut() == 1 && ft.Out(0) == errorType
			for i := 0; matches && i < len(want); i++ {
				matches = ft.In(i) == want[i]
			}
			if matches {
				return m.Func, i
			}
		}
		signatures := make([]string, len(forms))
		for i, params := range forms {
			signatures[i] = "(ctx context.Context" + paramList(params) + ")"
		}
		errs = append(errs, fmt.Errorf("the method %s.%s has the wrong signature: it takes %s and returns an error", typ, name, strings.Join(signatures, " or ")))

		return reflect.Value{}, 0
	}
	callback := func(name string, params ...reflect.Type) callbackMethod {
		fn, form := method(name, params, append([]reflect.Type{batchType}, params...))

		return callbackMethod{fn: fn, batch: form == 1}
	}
	if m, ok := typ.MethodByName("Middleware"); ok {
		ft := m.Func.Type()
		if ft.NumIn() != 1 || ft.NumOut() != 1 || ft.Out(0) != middlewareType {
			errs = append(errs, fmt.Errorf("the method %s.Middleware has the wrong signature: it takes no arguments and returns []queue.Middleware", typ))
		} else {
			d.middleware = m.Func
		}
	}
	d.handle, _ = method("Handle", nil)
	d.failed, _ = method("Failed", []reflect.Type{errorType})
	d.then = callback("Then")
	d.catch = callback("Catch", errorType)
	d.finally = callback("Finally")
	elem := typ
	if typ.Kind() == reflect.Pointer {
		elem = typ.Elem()
	}
	models, err := modelsOf(elem)
	if err != nil {
		errs = append(errs, err)
	}
	d.models = models

	switch {
	case len(errs) > 0:
	case d.name == "":
		errs = append(errs, fmt.Errorf("the job %s has an empty JobName", typ))
	case !d.handle.IsValid() && !d.then.fn.IsValid() && !d.catch.fn.IsValid() && !d.finally.fn.IsValid():
		errs = append(errs, fmt.Errorf("%s isn't a job or a callback: give it a method Handle(ctx context.Context) error", typ))
	case d.handle.IsValid() && (d.then.fn.IsValid() || d.catch.fn.IsValid() || d.finally.fn.IsValid()):
		errs = append(errs, fmt.Errorf("%s is a job and a callback: give its Then, Catch, or Finally to a type of its own", typ))
	}
	if options.DebounceFor > 0 && options.MaxWait > 0 && options.MaxWait < options.DebounceFor {
		errs = append(errs, fmt.Errorf("the job %s waits at most %s, less than it debounces for", typ, options.MaxWait))
	}

	return d, errors.Join(errs...)
}

// A callbackMethod is a callback's Then, Catch, or Finally, which may take
// the batch after ctx.
type callbackMethod struct {
	fn    reflect.Value
	batch bool
}

// call calls the method on callback, with the batch when it takes one, and
// then args.
func (m callbackMethod) call(callback any, ctx context.Context, batch *Batch, args ...reflect.Value) error {
	if !m.fn.IsValid() {
		return nil
	}
	if m.batch {
		args = append([]reflect.Value{reflect.ValueOf(batch)}, args...)
	}

	return call(m.fn, callback, ctx, args...)
}

// optionsOf returns the options that job's JobOptions method gives, or
// the zero options when it has none.
func optionsOf(job any) Options {
	if with, ok := job.(interface{ JobOptions() Options }); ok {
		return with.JobOptions()
	}

	return Options{}
}

func paramList(params []reflect.Type) string {
	names := map[reflect.Type]string{errorType: "err error", batchType: "batch *queue.Batch"}
	list := ""
	for _, p := range params {
		list += ", " + names[p]
	}

	return list
}

// defaultName is the job's type with its package path, such as
// app/jobs.ProcessPodcast.
func defaultName(typ reflect.Type) string {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.PkgPath() == "" {
		return typ.String()
	}

	return typ.PkgPath() + "." + typ.Name()
}

// marshal encodes the job as the queue stores it, with each model field
// holding its model's key.
func (d *definition) marshal(job any) ([]byte, error) {
	v := reflect.Indirect(reflect.ValueOf(job))
	if d.models == nil || !v.IsValid() {
		return json.Marshal(job)
	}
	stored, err := d.models.store(d.name, v)
	if err != nil {
		return nil, err
	}

	return json.Marshal(stored.Interface())
}

// read decodes a job of the definition's type, as the value its type
// points to, from its stored data. A job with model fields returns the
// stored value that holds their keys too, and its model fields are empty.
func (d *definition) read(data []byte) (job, stored reflect.Value, err error) {
	elem := d.typ
	if d.typ.Kind() == reflect.Pointer {
		elem = d.typ.Elem()
	}
	if d.models != nil {
		job, stored, err = d.models.read(data, elem)
	} else {
		ptr := reflect.New(elem)
		err = json.Unmarshal(data, ptr.Interface())
		job = ptr.Elem()
	}
	if err != nil {
		return job, stored, &UndecodableError{Job: d.name, Err: err}
	}

	return job, stored, nil
}

// value returns job, which read decoded, as a value of the definition's
// type.
func (d *definition) value(job reflect.Value) any {
	if d.typ.Kind() == reflect.Pointer {
		return job.Addr().Interface()
	}

	return job.Interface()
}

// call calls one of the definition's methods with the job, ctx, and args,
// and returns its error. A panic becomes a [PanicError].
func call(method reflect.Value, job any, ctx context.Context, args ...reflect.Value) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = newPanicError(recovered)
		}
	}()

	in := append([]reflect.Value{reflect.ValueOf(job), reflect.ValueOf(ctx)}, args...)
	if out := method.Call(in)[0]; !out.IsNil() {
		return out.Interface().(error)
	}

	return nil
}

// An UndecodableError is a job whose stored data doesn't decode as its
// type, such as after a field changed type. Retrying can't help, so the job
// fails for good.
type UndecodableError struct {
	Job string
	Err error
}

func (e *UndecodableError) Error() string {
	return fmt.Sprintf("queue: the job %s couldn't be read back: %v", e.Job, e.Err)
}

func (e *UndecodableError) Unwrap() error { return e.Err }
