package inertia

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"go.laravel.com/broadcast"
)

// Props maps prop names to values passed to an Inertia page component. A value
// may be any JSON-serializable value, a nested Props map, a function with
// signature func(context.Context) (T, error) that runs only when the prop is
// needed, or a [*Prop] returned by [Always], [Optional], [Defer], [Merge],
// [DeepMerge], [Once], [Scroll], or [Live]. Keys containing dots, such as
// "auth.permissions", merge into nested objects.
type Props map[string]any

// Func computes a prop value on demand. Partial reloads that do not request
// the prop skip calling it.
type Func func(ctx context.Context) (any, error)

// Lazy wraps a typed function as a [*Prop] that runs only when the page needs
// the prop, matching the behavior of [Func].
func Lazy[T any](fn func(ctx context.Context) (T, error)) *Prop {
	return &Prop{value: lazy(fn)}
}

func lazy[T any](fn func(ctx context.Context) (T, error)) Func {
	return func(ctx context.Context) (any, error) {
		return fn(ctx)
	}
}

// Prop configures how Inertia loads, merges, caches, or reloads a prop value.
// Construct one with [Always], [Optional], [Defer], [Merge], [DeepMerge],
// [Once], [Scroll], or [Live], and chain methods to combine behaviors:
//
//	"comments": inertia.Defer(loadComments).Merge().MatchOn("id"),
type Prop struct {
	value any

	load   loading
	group  string
	rescue bool

	merge      merging
	appendsAt  []string
	prependsAt []string
	matchOn    []string
	scroll     bool
	wrapper    string

	once    bool
	onceKey string
	expires time.Time
	ttl     time.Duration
	hasTTL  bool
	fresh   bool

	live     []liveListener
	liveErrs []error
	throttle *int64
}

// loading is when a page receives a prop.
type loading int

const (
	// loadEager props load with the page, and with a partial reload that
	// asks for them.
	loadEager loading = iota
	// loadAlways props load with every partial reload too.
	loadAlways
	// loadOptional props load only when a partial reload asks for them.
	loadOptional
	// loadDeferred props load in a request of their own, right after the
	// page renders.
	loadDeferred
)

type merging int

const (
	noMerge merging = iota
	appendItems
	prependItems
	deepMerge
)

// Always returns a [*Prop] that partial reloads include even when the client
// does not request it.
func Always(value any) *Prop {
	return &Prop{value: value, load: loadAlways}
}

// Optional returns a [*Prop] that is excluded from initial page visits and
// evaluated only when a partial reload requests it. Any function returning
// (T, error) works directly, such as a model query's Get method:
//
//	"posts": inertia.Optional(model.Query[models.Post]().Latest("id").Get),
func Optional[T any](fn func(ctx context.Context) (T, error)) *Prop {
	return &Prop{value: lazy(fn), load: loadOptional}
}

// Defer returns a [*Prop] that the client fetches in a separate request right
// after the page renders so slow queries do not block the initial response.
// Props in the same group load in one request. Omitting group uses "default":
//
//	"posts": inertia.Defer(model.Query[models.Post]().Latest("id").Get),
func Defer[T any](fn func(ctx context.Context) (T, error), group ...string) *Prop {
	p := &Prop{value: lazy(fn), load: loadDeferred, group: "default"}
	if len(group) > 0 {
		p.group = group[0]
	}

	return p
}

// Merge returns a [*Prop] whose items are appended to the client's existing
// value on partial reloads, such as a list that loads more items.
func Merge(value any) *Prop {
	return &Prop{value: value, merge: appendItems}
}

// DeepMerge returns a [*Prop] that partial reloads recursively merge into the
// client's existing value at every depth.
func DeepMerge(value any) *Prop {
	return &Prop{value: value, merge: deepMerge}
}

// Scroll returns an infinite-scroll [*Prop] for Inertia's <InfiniteScroll>
// component. Pass a paginator value that implements ScrollMetadata (such as a
// cursor paginator) or a [Func] that returns one:
//
//	"posts": inertia.Scroll(func(ctx context.Context) (any, error) {
//		return model.Query[models.Post]().Latest("id").CursorPaginate(ctx, r.Page(15))
//	}),
//
// When loading the next or previous page, the client requests only this prop
// and appends or prepends its items. Passing a [Func] avoids running queries
// for other props on those requests. If the resolved value does not implement
// ScrollMetadata, rendering the page fails with an error.
func Scroll(page any) *Prop {
	return &Prop{value: page, scroll: true}
}

// Once returns a [*Prop] that the client caches after its first load and
// reuses across subsequent page visits until it expires. If value is a
// function, it runs only when the client does not already hold the prop:
//
//	"plans": inertia.Once(model.Query[models.Plan]().OrderBy("price").Get).As("billing.plans"),
func Once(value any) *Prop {
	return &Prop{value: value, once: true}
}

// Live returns a [*Prop] that the client reloads whenever it receives any of
// the given broadcast events, equivalent to calling [Prop.Live] on a new prop.
func Live(value any, events ...broadcast.Event) *Prop {
	return (&Prop{value: value}).Live(events...)
}

// Live configures the prop to reload on the client whenever any of the given
// broadcast events arrive on the channels returned by each event's BroadcastOn
// method:
//
//	"order": inertia.Optional(loadOrder).Live(events.OrderUpdated{OrderID: id}),
//
// Live inspects only each event's channels and event name. It does not
// broadcast the event or call BroadcastWhen. Props listening for the same
// event reload together in a single request. Passing no events, an event with
// no channels, an invalid channel, or combining Live with merging causes page
// rendering to fail with an error.
func (p *Prop) Live(events ...broadcast.Event) *Prop {
	if len(events) == 0 {
		p.liveErrs = append(p.liveErrs, errors.New("Live needs at least one event"))
	}
	for _, event := range events {
		channels := event.BroadcastOn()
		if len(channels) == 0 {
			p.liveErrs = append(p.liveErrs, fmt.Errorf("%s broadcasts on no channels, so the prop can't listen for it: return its channels from BroadcastOn, or name one with LiveOn", reflect.TypeOf(event)))
		}
		for _, channel := range channels {
			p.listen(channel, broadcast.EventName(event))
		}
	}

	return p
}

// LiveOn configures the prop to reload whenever any of the given events arrive
// on channel, rather than on every channel returned by BroadcastOn. A zero
// value of the event type is enough to identify the event name:
//
//	"orders": inertia.Defer(loadOrders).LiveOn(broadcast.Private("orders"), events.OrderUpdated{}),
//
// Passing no events or an invalid channel causes page rendering to fail with
// an error.
func (p *Prop) LiveOn(channel broadcast.Channel, events ...broadcast.Event) *Prop {
	if len(events) == 0 {
		p.liveErrs = append(p.liveErrs, errors.New("LiveOn needs at least one event"))
	}
	for _, event := range events {
		p.listen(channel, broadcast.EventName(event))
	}

	return p
}

// Throttle limits how often the client reloads a live prop to at most once per
// d instead of the default one-second interval, coalescing all matching events
// received within that window. Calling Throttle on a prop without [Prop.Live]
// or [Prop.LiveOn] causes page rendering to fail with an error.
func (p *Prop) Throttle(d time.Duration) *Prop {
	ms := d.Milliseconds()
	p.throttle = &ms

	return p
}

// listen adds event to the prop's listener on channel, keeping at most one
// listener per channel.
func (p *Prop) listen(channel broadcast.Channel, event string) {
	if err := channel.Validate(); err != nil {
		p.liveErrs = append(p.liveErrs, err)
		return
	}
	wire := liveChannel{Name: channel.Name(), Type: channelTypes[channel.Kind()]}
	i := slices.IndexFunc(p.live, func(l liveListener) bool { return l.Channel == wire })
	if i < 0 {
		p.live = append(p.live, liveListener{Channel: wire})
		i = len(p.live) - 1
	}
	if !slices.Contains(p.live[i].Events, event) {
		p.live[i].Events = append(p.live[i].Events, event)
	}
}

// channelTypes are the channel types the client's live transports take.
var channelTypes = map[broadcast.Kind]string{
	broadcast.PublicChannel:   "public",
	broadcast.PrivateChannel:  "private",
	broadcast.PresenceChannel: "presence",
}

// Merge configures the prop so partial reloads append its items to the
// client's existing list.
func (p *Prop) Merge() *Prop {
	p.merge = appendItems

	return p
}

// Prepend configures the prop so partial reloads prepend its items before the
// client's existing list.
func (p *Prop) Prepend() *Prop {
	p.merge = prependItems

	return p
}

// AppendAt configures partial reloads to append the nested list at path (such
// as a paginator's "data" field) while replacing the rest of the prop:
//
//	"users": inertia.Merge(paginator).AppendAt("data"),
//
// Call AppendAt more than once to append at additional paths.
func (p *Prop) AppendAt(path string) *Prop {
	p.appendsAt = append(p.appendsAt, path)
	if p.merge == noMerge {
		p.merge = appendItems
	}

	return p
}

// PrependAt configures partial reloads to prepend the nested list at path
// before the client's existing items, while replacing the rest of the prop.
func (p *Prop) PrependAt(path string) *Prop {
	p.prependsAt = append(p.prependsAt, path)
	if p.merge == noMerge {
		p.merge = appendItems
	}

	return p
}

// DeepMerge configures partial reloads to merge the prop recursively at every
// depth.
func (p *Prop) DeepMerge() *Prop {
	p.merge = deepMerge

	return p
}

// MatchOn names the key fields (such as "id") used to identify items during a
// merge so the client replaces matching items instead of appending duplicates.
func (p *Prop) MatchOn(fields ...string) *Prop {
	p.matchOn = append(p.matchOn, fields...)

	return p
}

// Wrapper sets the JSON field name that holds a scroll prop's items when the
// paginator uses a key other than "data":
//
//	"posts": inertia.Scroll(loadPosts).Wrapper("items"),
func (p *Prop) Wrapper(key string) *Prop {
	p.wrapper = key

	return p
}

// Once marks the prop to be cached by the client after its first load and
// reused on later visits.
func (p *Prop) Once() *Prop {
	p.once = true

	return p
}

// As marks the prop as a once prop cached under key instead of its prop name
// so pages using different prop names share the same cached value:
//
//	"plans": inertia.Once(loadPlans).As("billing.plans"),
func (p *Prop) As(key string) *Prop {
	p.once = true
	p.onceKey = key

	return p
}

// For marks the prop as a once prop that expires after d, after which the
// client reloads it on the next visit:
//
//	"plans": inertia.Once(loadPlans).For(24 * time.Hour),
func (p *Prop) For(d time.Duration) *Prop {
	p.once = true
	p.ttl = d
	p.hasTTL = true
	p.expires = time.Time{}

	return p
}

// Until marks the prop as a once prop that expires at t, after which the
// client reloads it on the next visit.
func (p *Prop) Until(t time.Time) *Prop {
	p.once = true
	p.expires = t
	p.ttl = 0
	p.hasTTL = false

	return p
}

// Fresh forces a once prop to be sent on this response even if the client
// already has it cached, such as after the underlying data changed. Calling
// Fresh() always refreshes the prop; passing a condition refreshes it only
// when the condition is true:
//
//	"plans": inertia.Once(loadPlans).Fresh(r.URL.Query().Get("refresh") == "1"),
func (p *Prop) Fresh(when ...bool) *Prop {
	p.fresh = len(when) == 0 || when[0]

	return p
}

// Rescue catches errors returned while evaluating a deferred prop, reports
// them to the application error handler, and omits the prop so the page can
// render its fallback UI instead of failing the request.
func (p *Prop) Rescue() *Prop {
	p.rescue = true

	return p
}
