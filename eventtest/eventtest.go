// Package eventtest records the events an application dispatches, in
// place of running their listeners, so a test can check that the code it
// exercises dispatched the right ones:
//
//	func TestPlacingAnOrder(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		dispatched := eventtest.New(client)
//
//		client.Post("/orders", url.Values{"total": {"2500"}}).AssertRedirect("/orders")
//
//		dispatched.AssertDispatched(func(e events.OrderPlaced) bool {
//			return e.Total == 2500
//		})
//	}
package eventtest

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"go.laravel.com/event"
	"go.laravel.com/internal/fake"
)

// A Fake holds the events an application dispatched, in place of running
// their listeners. [New] returns one.
type Fake struct {
	t      testing.TB
	only   []reflect.Type
	except []reflect.Type

	mu     sync.Mutex
	events []any
}

// An Option selects the events a [Fake] records.
type Option func(r *Fake)

// Only records only events of the types of these, such as
// eventtest.Only(events.OrderPlaced{}). Other events run their listeners,
// and the recorder doesn't record them.
func Only(events ...any) Option {
	return func(r *Fake) {
		r.only = append(r.only, types(events)...)
	}
}

// Except records every event but those of the types of these, which run
// their listeners.
func Except(events ...any) Option {
	return func(r *Fake) {
		r.except = append(r.except, types(events)...)
	}
}

// New returns a fake that fails t when an assertion fails. Give it to
// laraveltest.New, and the application records its events in place of
// running their listeners. It records model events too, such as
// model.Created. Inside a transaction, it records an event when the
// transaction commits, and not at all when it rolls back.
func New(client interface{ Context() context.Context }, with ...Option) *Fake {
	r := &Fake{}
	for _, option := range with {
		option(r)
	}
	r.t = fake.Install(client, "eventtest.New", "keep the fake that call returned, and assert on it", func(app interface{ Events() *event.Dispatcher }) bool {
		return app.Events().Fake(r)
	})

	return r
}

// Records reports whether r records events of this one's type.
func (r *Fake) Records(event any) bool {
	t := reflect.TypeOf(event)

	return (len(r.only) == 0 || slices.Contains(r.only, t)) && !slices.Contains(r.except, t)
}

// Record records an event.
func (r *Fake) Record(event any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = append(r.events, event)
}

// Dispatched returns the recorded events of type E, in the order they were
// dispatched. When E is an interface, they're the events that implement
// it.
func (r *Fake) Dispatched[E any]() []E {
	var dispatched []E
	for _, event := range r.recorded() {
		if e, ok := event.(E); ok {
			dispatched = append(dispatched, e)
		}
	}

	return dispatched
}

// AssertDispatched asserts that an event of type E was dispatched, and
// that every match, when there are any, accepts it:
//
//	fake.AssertDispatched[events.OrderPlaced]()
//	fake.AssertDispatched(func(e events.OrderPlaced) bool { return e.Total == 2500 })
func (r *Fake) AssertDispatched[E any](match ...func(E) bool) {
	r.t.Helper()

	dispatched := r.Dispatched[E]()
	if len(matching(dispatched, match)) > 0 {
		return
	}
	if len(match) > 0 && len(dispatched) > 0 {
		r.t.Errorf("eventtest: expected a %s that matches, but none of the %d dispatched matches", name[E](), len(dispatched))
		return
	}
	r.t.Errorf("eventtest: expected a %s to be dispatched, but it wasn't. Dispatched: %s", name[E](), r.names())
}

// AssertDispatchedTimes asserts that events of type E were dispatched
// times times.
func (r *Fake) AssertDispatchedTimes[E any](times int) {
	r.t.Helper()

	if dispatched := len(r.Dispatched[E]()); dispatched != times {
		r.t.Errorf("eventtest: expected %s to be dispatched %d times, but it was dispatched %d", name[E](), times, dispatched)
	}
}

// AssertNotDispatched asserts that no event of type E was dispatched, or,
// with match, that none was that every match accepts.
func (r *Fake) AssertNotDispatched[E any](match ...func(E) bool) {
	r.t.Helper()

	if found := len(matching(r.Dispatched[E](), match)); found > 0 {
		r.t.Errorf("eventtest: expected no %s to be dispatched, but %d were", name[E](), found)
	}
}

// AssertNothingDispatched asserts that r recorded no events.
func (r *Fake) AssertNothingDispatched() {
	r.t.Helper()

	if len(r.recorded()) > 0 {
		r.t.Errorf("eventtest: expected no events to be dispatched. Dispatched: %s", r.names())
	}
}

func (r *Fake) recorded() []any {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.events)
}

func (r *Fake) names() string {
	events := r.recorded()
	if len(events) == 0 {
		return "nothing"
	}
	names := make([]string, len(events))
	for i, event := range events {
		names[i] = fmt.Sprintf("%T", event)
	}

	return fmt.Sprint(names)
}

func matching[E any](events []E, match []func(E) bool) []E {
	return slices.DeleteFunc(events, func(e E) bool {
		return slices.ContainsFunc(match, func(m func(E) bool) bool { return !m(e) })
	})
}

func name[E any]() string {
	return reflect.TypeFor[E]().String()
}

func types(events []any) []reflect.Type {
	t := make([]reflect.Type, len(events))
	for i, event := range events {
		t[i] = reflect.TypeOf(event)
	}

	return t
}
