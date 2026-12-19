package scope

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

type finishKey struct{}

const (
	finishEmpty uint32 = iota
	finishActive
	finishClosed
)

type finishEntry struct {
	key    any
	hasKey bool
	values context.Context
	fn     func(context.Context) error
}

// A Finisher holds finish callbacks registered for one unit of work.
// The zero Finisher is ready to use.
type Finisher struct {
	state   atomic.Uint32
	mu      sync.Mutex
	entries []finishEntry
	keys    map[any]int
	// holds counts the work f is held open for, and held records that Close
	// left the callbacks to the Release that ends the last hold. released
	// is what that Release runs after them.
	holds    int
	held     bool
	released []func()
}

type finishContext struct {
	context.Context
	finisher *Finisher
}

func (c *finishContext) Value(k any) any {
	if k == (finishKey{}) {
		return c.finisher
	}

	return c.Context.Value(k)
}

// WithFinish returns a copy of ctx with a fresh [Finisher] and that finisher.
// Entry points call [Finisher.Close] when their unit of work ends.
func WithFinish(ctx context.Context) (context.Context, *Finisher) {
	f := &Finisher{}

	return &finishContext{Context: ctx, finisher: f}, f
}

// WithFinisher returns a copy of ctx carrying f as its unit of work's
// [Finisher], allowing callers to pack f into an existing allocation.
func WithFinisher(ctx context.Context, f *Finisher) context.Context {
	return &finishContext{Context: ctx, finisher: f}
}

// OnFinish registers fn to run when ctx's unit of work finishes. values holds
// the context values captured at registration (without cancellation or inner
// transactions). OnFinish panics if fn is nil, if ctx carries no application
// scope or no owned finish lifecycle, or if the unit of work has already
// finished.
func OnFinish(ctx context.Context, function string, values context.Context, fn func(context.Context) error) {
	registerFinish(ctx, function, false, nil, values, fn)
}

// OnFinishFor registers fn under key to run when ctx's unit of work finishes,
// replacing any earlier pending callback for key in place. It follows the same
// panic rules as [OnFinish].
func OnFinishFor(ctx context.Context, function string, key any, values context.Context, fn func(context.Context) error) {
	registerFinish(ctx, function, true, key, values, fn)
}

func registerFinish(ctx context.Context, function string, hasKey bool, entryKey any, values context.Context, fn func(context.Context) error) {
	if fn == nil {
		panic(function + ": callback must not be nil")
	}
	if ctx.Value(key{}) == nil {
		missing(function)
	}
	f, _ := ctx.Value(finishKey{}).(*Finisher)
	if f == nil {
		panic(fmt.Sprintf("%s needs a unit of work owned by Laravel (a request, command, job, scheduled task, tick, background task, or client.Context() in a test); contexts from app.Context() have no finish lifecycle", function))
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.state.Load() == finishClosed {
		panic(fmt.Sprintf("%s cannot register a callback after its unit of work has already finished; wait for spawned goroutines before returning or start independent work with laravel.Background", function))
	}

	entry := finishEntry{key: entryKey, hasKey: hasKey, values: values, fn: fn}
	if hasKey {
		if idx, exists := f.keys[entryKey]; exists {
			f.entries[idx] = entry
			return
		}
		if f.keys == nil {
			f.keys = map[any]int{}
		}
		f.keys[entryKey] = len(f.entries)
	}
	f.entries = append(f.entries, entry)
	f.state.Store(finishActive)
}

// Drain runs all pending finish callbacks in registration order, including
// callbacks registered while earlier ones run, while leaving f open for later
// registrations (such as from a streamed response producer). While f is held,
// Drain runs nothing.
func (f *Finisher) Drain(ctx context.Context) {
	if f.state.Load() != finishEmpty {
		f.drain(ctx, false)
	}
}

// Close runs all pending finish callbacks in registration order and closes f
// so later registrations panic. Calling Close more than once is a no-op. While
// f is held, the last [Finisher.Release] runs the callbacks and closes f
// instead.
func (f *Finisher) Close(ctx context.Context) {
	if state := f.state.Load(); state == finishClosed {
		return
	} else if state == finishEmpty && f.state.CompareAndSwap(finishEmpty, finishClosed) {
		return
	}

	f.mu.Lock()
	f.held = f.held || f.holds > 0
	held := f.held
	f.mu.Unlock()
	if !held {
		f.drain(ctx, true)
	}
}

// Hold keeps f open for work that may outlast its unit of work's owner, such
// as a handler still running past its timeout: the work can still register
// callbacks, and none run until it calls [Finisher.Release].
func (f *Finisher) Hold() {
	f.mu.Lock()
	f.holds++
	// Close and Drain return at once for an empty f, without locking.
	f.state.CompareAndSwap(finishEmpty, finishActive)
	f.mu.Unlock()
}

// Release ends a [Finisher.Hold]. The Release that ends the last one runs the
// pending callbacks with ctx and closes f, if Close left that to it, and then
// runs after and the functions that earlier Releases passed, even if a
// callback's error report panics.
func (f *Finisher) Release(ctx context.Context, after func()) {
	f.mu.Lock()
	f.holds--
	f.released = append(f.released, after)
	if f.holds > 0 {
		f.mu.Unlock()
		return
	}
	released := f.released
	f.released = nil
	held := f.held
	f.mu.Unlock()

	defer func() {
		for _, fn := range released {
			fn()
		}
	}()
	if held {
		// Nothing closes f again after a panic, as the owner's deferred
		// Close does.
		defer f.drain(ctx, true)
		f.drain(ctx, true)
	}
}

func (f *Finisher) drain(ctx context.Context, closeAfter bool) {
	for {
		f.mu.Lock()
		if f.holds > 0 {
			f.mu.Unlock()
			return
		}
		if len(f.entries) == 0 {
			if closeAfter {
				f.state.Store(finishClosed)
			}
			f.mu.Unlock()
			return
		}
		batch := f.entries
		f.entries = nil
		f.keys = nil
		f.mu.Unlock()

		for _, entry := range batch {
			runCtx := finishRunContext{lifetime: ctx, values: entry.values}
			runFinish(runCtx, entry.fn)
		}
	}
}

func runFinish(ctx context.Context, fn func(context.Context) error) {
	if runner, ok := Find[interface {
		RunFinish(ctx context.Context, fn func(context.Context) error)
	}](ctx); ok {
		runner.RunFinish(ctx, fn)
		return
	}

	err := func() (err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("panic: %v", recovered)
			}
		}()

		return fn(ctx)
	}()
	if err != nil {
		Logger(ctx).ErrorContext(ctx, err.Error())
	}
}

// finishRunContext combines the unit of work's live lifetime (Deadline, Done,
// Err, and cancellation cause) with the non-cancellation values captured when
// OnFinish was called.
type finishRunContext struct {
	lifetime context.Context
	values   context.Context
}

func (c finishRunContext) Deadline() (time.Time, bool) { return c.lifetime.Deadline() }
func (c finishRunContext) Done() <-chan struct{}       { return c.lifetime.Done() }
func (c finishRunContext) Err() error                  { return c.lifetime.Err() }

func (c finishRunContext) Value(k any) any {
	if c.values != nil {
		if v := c.values.Value(k); v != nil {
			return v
		}
	}

	return c.lifetime.Value(k)
}
