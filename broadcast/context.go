package broadcast

import (
	"context"

	"go.laravel.com/internal/scope"
)

// From returns the [Broadcaster] from the application scope in ctx. Use it for
// operations that the package-level helpers do not cover, such as broadcasting
// an event without running its listeners:
//
//	err := broadcast.From(r).Event(r, events.OrderShipped{OrderID: 42})
//
// From panics if ctx does not carry an application scope, such as
// [context.Background].
func From(ctx context.Context) *Broadcaster {
	return from(ctx, "broadcast.From")
}

// from returns the application's broadcaster. function names the exported
// function that needed it, for the panic.
func from(ctx context.Context, function string) *Broadcaster {
	return scope.Get[interface{ Broadcast() *Broadcaster }](ctx, function).Broadcast()
}

// Send queues a standalone message on channel using the application's
// [Broadcaster], as [Broadcaster.Send] does:
//
//	err := broadcast.Send(ctx, broadcast.Private("exports.42"), "export.progress", map[string]any{"percent": 75})
//
// Send panics if ctx does not carry an application scope.
func Send(ctx context.Context, channel Channel, name string, payload any) error {
	return from(ctx, "broadcast.Send").Send(ctx, channel, name, payload)
}

// SendNow publishes a standalone message on channel immediately without using
// the queue, returning any validation or connection error directly.
//
// SendNow panics if ctx does not carry an application scope.
func SendNow(ctx context.Context, channel Channel, name string, payload any) error {
	return from(ctx, "broadcast.SendNow").SendNow(ctx, channel, name, payload)
}

// Via returns an unbound [Broadcaster] that publishes through the connection
// named name, overriding the default connection unless an event defines
// BroadcastVia. The application scope is resolved from ctx when a publish
// method is called:
//
//	err := broadcast.Via("reverb").Send(ctx, broadcast.Private("exports.42"), "export.progress", progress)
func Via(name string) *Broadcaster {
	return new(Broadcaster).Via(name)
}

// OnConnection returns an unbound [Broadcaster] that queues broadcasts on the
// queue connection named name, unless an event's BroadcastQueue specifies
// another. The application scope is resolved from ctx when a publish method is
// called.
func OnConnection(name string) *Broadcaster {
	return new(Broadcaster).OnConnection(name)
}

// OnQueue returns an unbound [Broadcaster] that queues broadcasts on the queue
// named name, unless an event's BroadcastQueue specifies another. The
// application scope is resolved from ctx when a publish method is called:
//
//	err := broadcast.OnQueue("exports").Send(ctx, broadcast.Private("exports.42"), "export.progress", progress)
func OnQueue(name string) *Broadcaster {
	return new(Broadcaster).OnQueue(name)
}
