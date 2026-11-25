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

// Props are a page's props, by name. A value may be any value that encodes
// as JSON, nested Props, a function that takes a context and returns a
// value and an error, which runs only when the page needs the prop, such
// as a query's Get method, or a [Prop] such as [Defer]. A key with dots,
// such as "auth.permissions", sets a nested prop.
type Props map[string]any

// A Func computes a prop when the page needs it. A partial reload that
// doesn't ask for the prop doesn't run it.
type Func func(ctx context.Context) (any, error)

// Lazy returns a prop that runs fn only when the page needs the prop, as a
// [Func] does, for a function that returns any type.
func Lazy[T any](fn func(ctx context.Context) (T, error)) *Prop {
	return &Prop{value: lazy(fn)}
}

func lazy[T any](fn func(ctx context.Context) (T, error)) Func {
	return func(ctx context.Context) (any, error) {
		return fn(ctx)
	}
}

// A Prop is a prop with a behavior, made by [Always], [Optional], [Defer],
// [Merge], [DeepMerge], [Once], [Scroll], or [Live]. Its methods add more behaviors, so a
// deferred prop may also merge:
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

// Always returns a prop that a partial reload includes even when it doesn't
// ask for it.
func Always(value any) *Prop {
	return &Prop{value: value, load: loadAlways}
}

// Optional returns a prop that a page receives only when a partial reload
// asks for it. fn may return any type, so a query's Get method works as it
// is:
//
//	"posts": inertia.Optional(model.Query[models.Post]().Latest("id").Get),
func Optional[T any](fn func(ctx context.Context) (T, error)) *Prop {
	return &Prop{value: lazy(fn), load: loadOptional}
}

// Defer returns a prop that the page loads in a request of its own, right
// after it renders, so a slow query doesn't hold up the page. Props in the
// same group load together, and no group is the group "default".
//
//	"posts": inertia.Defer(model.Query[models.Post]().Latest("id").Get),
func Defer[T any](fn func(ctx context.Context) (T, error), group ...string) *Prop {
	p := &Prop{value: lazy(fn), load: loadDeferred, group: "default"}
	if len(group) > 0 {
		p.group = group[0]
	}

	return p
}

// Merge returns a prop whose items a partial reload appends to the ones the
// page has, as for a list that loads more.
func Merge(value any) *Prop {
	return &Prop{value: value, merge: appendItems}
}

// DeepMerge returns a prop that a partial reload merges into the page's
// value at every depth.
func DeepMerge(value any) *Prop {
	return &Prop{value: value, merge: deepMerge}
}

// Scroll returns an infinite scroll prop, for Inertia's <InfiniteScroll>
// component. Its value is a page of items, such as a
// pagination.CursorPaginator, or a [Func] that reads one:
//
//	"posts": inertia.Scroll(func(ctx context.Context) (any, error) {
//		return model.Query[models.Post]().Latest("id").CursorPaginate(ctx, r.Page(15))
//	}),
//
// To load another page, the component asks for the prop alone, and the
// client appends the page's data items to the ones it has, or prepends
// them for a previous page. Pass a Func, so that request skips the other
// props' queries. A page is any value with a ScrollMetadata method, as the
// pagination package's paginators have.
func Scroll(page any) *Prop {
	return &Prop{value: page, scroll: true}
}

// Once returns a prop that the client keeps after its first load and reuses
// on later pages that have it, until it expires. Its value may be a
// function, as a value in [Props] may, which then runs only when the client
// doesn't have the prop yet:
//
//	"plans": inertia.Once(model.Query[models.Plan]().OrderBy("price").Get).As("billing.plans"),
func Once(value any) *Prop {
	return &Prop{value: value, once: true}
}

// Live returns a prop that the page reloads whenever it receives one of
// the broadcast events, as [Prop.Live] does.
func Live(value any, events ...broadcast.Event) *Prop {
	return (&Prop{value: value}).Live(events...)
}

// Live makes the page reload the prop whenever it receives one of the
// broadcast events, on each channel the event's BroadcastOn returns:
//
//	"order": inertia.Optional(loadOrder).Live(events.OrderUpdated{OrderID: id}),
//
// Live only reads each event's channels and name, from its BroadcastAs
// method or its type. It doesn't broadcast the event or call its
// BroadcastWhen. The client reloads the props that listen for one event
// together, in one request. An event that broadcasts on no channels, or a
// live prop that merges, fails the page when it renders.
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

// LiveOn makes the page reload the prop whenever it receives one of the
// events on channel alone, rather than on every channel the events
// broadcast on. An event's zero value names it:
//
//	"orders": inertia.Defer(loadOrders).LiveOn(broadcast.Private("orders"), events.OrderUpdated{}),
func (p *Prop) LiveOn(channel broadcast.Channel, events ...broadcast.Event) *Prop {
	if len(events) == 0 {
		p.liveErrs = append(p.liveErrs, errors.New("LiveOn needs at least one event"))
	}
	for _, event := range events {
		p.listen(channel, broadcast.EventName(event))
	}

	return p
}

// Throttle makes the client reload a live prop at most once per d, in
// place of once a second. It reloads once for all the events it receives
// in that time.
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

// Merge makes a partial reload append the prop's items to the page's.
func (p *Prop) Merge() *Prop {
	p.merge = appendItems

	return p
}

// Prepend makes a partial reload put the prop's items before the page's.
func (p *Prop) Prepend() *Prop {
	p.merge = prependItems

	return p
}

// AppendAt makes a partial reload append the items at path inside the
// prop to the page's, such as the data of a paginator, and replace the
// rest of the prop:
//
//	"users": inertia.Merge(paginator).AppendAt("data"),
//
// Call it again to append at several paths.
func (p *Prop) AppendAt(path string) *Prop {
	p.appendsAt = append(p.appendsAt, path)
	if p.merge == noMerge {
		p.merge = appendItems
	}

	return p
}

// PrependAt makes a partial reload put the items at path inside the prop
// before the page's, as [Prop.AppendAt] appends them.
func (p *Prop) PrependAt(path string) *Prop {
	p.prependsAt = append(p.prependsAt, path)
	if p.merge == noMerge {
		p.merge = appendItems
	}

	return p
}

// DeepMerge makes a partial reload merge the prop at every depth.
func (p *Prop) DeepMerge() *Prop {
	p.merge = deepMerge

	return p
}

// MatchOn names the fields that identify a merged prop's items, such as id,
// so the client replaces an item it has instead of adding it again.
func (p *Prop) MatchOn(fields ...string) *Prop {
	p.matchOn = append(p.matchOn, fields...)

	return p
}

// Wrapper names the key that holds a scroll prop's items, which the client
// appends or prepends, for a page whose items aren't in data:
//
//	"posts": inertia.Scroll(loadPosts).Wrapper("items"),
func (p *Prop) Wrapper(key string) *Prop {
	p.wrapper = key

	return p
}

// Once makes the client keep the prop after its first load.
func (p *Prop) Once() *Prop {
	p.once = true

	return p
}

// As makes the prop a once prop that the client keeps under key, in place
// of the prop's name, so pages that name it differently share it:
//
//	"plans": inertia.Once(loadPlans).As("billing.plans"),
func (p *Prop) As(key string) *Prop {
	p.once = true
	p.onceKey = key

	return p
}

// Until makes a once prop expire at t, after which the client loads it
// again.
func (p *Prop) Until(t time.Time) *Prop {
	p.once = true
	p.expires = t

	return p
}

// Fresh sends a once prop even when the client already has it, such as
// after the data behind it changed.
func (p *Prop) Fresh() *Prop {
	p.fresh = true

	return p
}

// Rescue makes a deferred prop that fails report its error and leave the
// prop out, so the page shows its fallback instead of an error.
func (p *Prop) Rescue() *Prop {
	p.rescue = true

	return p
}
