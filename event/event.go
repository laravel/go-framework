// Package event dispatches an application's events to the listeners that
// react to them.
//
// An event is a value of any type, such as an OrderPlaced struct, and a
// listener is a function that takes one:
//
//	events := event.New([]event.Listener{
//		event.Listen(func(ctx context.Context, e OrderPlaced) error {
//			slog.InfoContext(ctx, "Order placed.", "order", e.OrderID)
//			return nil
//		}),
//	})
//
//	err := events.Dispatch(ctx, OrderPlaced{OrderID: 42})
//
// An application lists its listeners in Options.Listeners with
// laravel.Listen, and [Dispatch] dispatches to the listeners of the
// application that its ctx carries. An event dispatched with a context
// that's in a transaction waits for the commit to reach its listeners.
package event

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// A Listener reacts to the events of one type. [Listen] and
// [ListenAtDispatch] make one.
//
// A listener whose event type is an interface receives every event that
// implements it, so a listener of any receives every event.
type Listener struct {
	event           reflect.Type
	handle          func(ctx context.Context, event any) error
	atDispatch      bool
	continueOnError bool
}

// Listen returns a listener that calls handle with each event of type E.
// Dispatched in a transaction, it runs once the transaction commits, with a
// context outside the transaction.
func Listen[E any](handle func(ctx context.Context, event E) error) Listener {
	return Listener{
		event: reflect.TypeFor[E](),
		handle: func(ctx context.Context, event any) error {
			return handle(ctx, event.(E))
		},
	}
}

// ListenAtDispatch returns a listener that calls handle with each event of
// type E as soon as it's dispatched, with the dispatch's ctx, rather than
// after the commit. Dispatched in a transaction, its writes through ctx join
// the transaction, and its error fails the dispatch, so returning it from
// the transaction rolls the transaction back.
func ListenAtDispatch[E any](handle func(ctx context.Context, event E) error) Listener {
	return Listener{
		event: reflect.TypeFor[E](),
		handle: func(ctx context.Context, event any) error {
			return handle(ctx, event.(E))
		},
		atDispatch: true,
	}
}

// ContinueOnError returns a copy of l whose error doesn't stop the
// listeners after it. Dispatch runs them, then returns l's error joined
// with theirs. Laravel's broadcasting listener uses it, so a failed
// broadcast doesn't skip the work that other listeners do.
func (l Listener) ContinueOnError() Listener {
	l.continueOnError = true

	return l
}

// receives reports whether the listener receives events of type t.
func (l Listener) receives(t reflect.Type) bool {
	if l.event.Kind() == reflect.Interface {
		return t.Implements(l.event)
	}

	return t == l.event
}

// A Fake takes the place of the listeners of the events it records, in
// tests. eventtest.New installs one with [Dispatcher.Fake].
type Fake interface {
	// Records reports whether the fake records events of this one's type.
	// Events it doesn't record run their listeners.
	Records(event any) bool
	// Record records an event.
	Record(event any)
}

// A Dispatcher runs the listeners of each event it dispatches. A nil
// *Dispatcher dispatches every event to no listener.
type Dispatcher struct {
	all  []Listener
	fake fake.Slot[Fake]
	// byType holds each event type's listeners, in registration order,
	// once an event of the type has been dispatched.
	byType sync.Map
}

// New returns a dispatcher with these listeners.
func New(all []Listener) *Dispatcher {
	return &Dispatcher{all: all}
}

// Fake makes f record the events it selects, in place of running their
// listeners, from now on. It reports false, and changes nothing, when the
// dispatcher has a fake already. eventtest.New calls it.
func (d *Dispatcher) Fake(f Fake) bool {
	return d.fake.Set(f)
}

// Dispatch dispatches event to the listeners of the application that ctx
// carries, as [Dispatcher.Dispatch] does, for code below a handler that has
// only a context:
//
//	func Place(ctx context.Context, order models.Order) error {
//		return db.Transaction(ctx, func(ctx context.Context) error {
//			if err := model.Create(ctx, &order); err != nil {
//				return err
//			}
//
//			return event.Dispatch(ctx, events.OrderPlaced{OrderID: order.ID})
//		})
//	}
//
// It panics when ctx doesn't carry the application, such as
// context.Background().
func Dispatch(ctx context.Context, event any) error {
	return scope.Get[interface{ Events() *Dispatcher }](ctx, "event.Dispatch").Events().Dispatch(ctx, event)
}

// mutedKey is the context key of [Muted].
type mutedKey struct{}

// Muted returns a copy of ctx whose dispatches reach no listener, and no
// fake, such as for a seeder whose model writes shouldn't send email:
//
//	err := model.Create(event.Muted(ctx), &user)
func Muted(ctx context.Context) context.Context {
	return context.WithValue(ctx, mutedKey{}, true)
}

func muted(ctx context.Context) bool {
	return ctx.Value(mutedKey{}) != nil
}

// Dispatch runs the listeners of event, one after another in the order
// they were registered, and returns the first one's error, which stops the
// listeners after it, unless the failed listener is from
// [Listener.ContinueOnError]. Listeners run in the caller's goroutine with
// ctx.
//
// When ctx is in a transaction, as inside db.Transaction, Dispatch runs
// the listeners from [ListenAtDispatch] in it, and holds the others until
// the outermost transaction commits, as db.AfterCommit does. A rollback
// discards them. When a held listener fails, the data stays committed, and
// the transaction reports the error as a *db.AfterCommitError rather than
// returning it.
//
// An event whose AtDispatch method returns true runs all of its listeners
// in the transaction, as if each were from [ListenAtDispatch], and a fake
// records it at once:
//
//	func (OrderPlaced) AtDispatch() bool { return true }
func (d *Dispatcher) Dispatch(ctx context.Context, event any) error {
	if d == nil || muted(ctx) {
		return nil
	}
	if event == nil {
		panic("event: Dispatch needs an event, such as OrderPlaced{OrderID: 42}, but got nil")
	}

	now := !db.InTransaction(ctx) || runsAtDispatch(event)
	if f, ok := d.fake.Get(); ok && f.Records(event) {
		if now {
			f.Record(event)
			return nil
		}
		return db.AfterCommit(ctx, func(context.Context) error {
			f.Record(event)
			return nil
		})
	}

	listeners := d.of(reflect.TypeOf(event))
	if now {
		return d.run(ctx, listeners, event)
	}

	var atDispatch, afterCommit []Listener
	for _, l := range listeners {
		if l.atDispatch {
			atDispatch = append(atDispatch, l)
		} else {
			afterCommit = append(afterCommit, l)
		}
	}
	if err := d.run(ctx, atDispatch, event); err != nil {
		return err
	}
	if len(afterCommit) == 0 {
		return nil
	}

	return db.AfterCommit(ctx, func(ctx context.Context) error {
		return d.run(ctx, afterCommit, event)
	})
}

// runsAtDispatch reports whether the event runs all of its listeners when
// it's dispatched, as its AtDispatch method says.
func runsAtDispatch(event any) bool {
	e, ok := event.(interface{ AtDispatch() bool })

	return ok && e.AtDispatch()
}

// HasListeners reports whether dispatching event with ctx would reach a
// listener, or a fake that records it.
func (d *Dispatcher) HasListeners(ctx context.Context, event any) bool {
	if d == nil || muted(ctx) {
		return false
	}

	f, ok := d.fake.Get()

	return (ok && f.Records(event)) || len(d.of(reflect.TypeOf(event))) > 0
}

func (d *Dispatcher) run(ctx context.Context, listeners []Listener, event any) error {
	var errs []error
	for _, l := range listeners {
		if err := l.handle(ctx, event); err != nil {
			errs = append(errs, err)
			if !l.continueOnError {
				break
			}
		}
	}
	if len(errs) == 1 {
		return errs[0]
	}

	return errors.Join(errs...)
}

// of returns the listeners of events of type t.
func (d *Dispatcher) of(t reflect.Type) []Listener {
	if cached, ok := d.byType.Load(t); ok {
		return cached.([]Listener)
	}

	var matching []Listener
	for _, listener := range d.all {
		if listener.receives(t) {
			matching = append(matching, listener)
		}
	}
	d.byType.Store(t, matching)

	return matching
}
