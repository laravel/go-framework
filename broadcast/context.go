package broadcast

import (
	"context"

	"go.laravel.com/internal/scope"
)

// From returns the broadcaster of the application that ctx carries, for
// what the package's functions don't cover, such as broadcasting an event
// without running its listeners:
//
//	err := broadcast.From(r).Event(r, events.OrderShipped{OrderID: 42})
//
// It panics when ctx doesn't carry the application, such as
// context.Background().
func From(ctx context.Context) *Broadcaster {
	return from(ctx, "broadcast.From")
}

// from returns the application's broadcaster. function names the exported
// function that needed it, for the panic.
func from(ctx context.Context, function string) *Broadcaster {
	return scope.Get[interface{ Broadcast() *Broadcaster }](ctx, function).Broadcast()
}

// Send queues a message that isn't an event on channel, through the
// broadcaster of the application that ctx carries, as [Broadcaster.Send]
// does:
//
//	err := broadcast.Send(ctx, broadcast.Private("exports.42"), "export.progress", map[string]any{"percent": 75})
//
// It panics when ctx doesn't carry the application.
func Send(ctx context.Context, channel Channel, name string, payload any) error {
	return from(ctx, "broadcast.Send").Send(ctx, channel, name, payload)
}

// SendNow publishes a message as [Send] does, but at once, without the
// queue, and returns the connection's error.
func SendNow(ctx context.Context, channel Channel, name string, payload any) error {
	return from(ctx, "broadcast.SendNow").SendNow(ctx, channel, name, payload)
}

// Via starts a broadcaster that publishes through the connection named
// name, as an event's BroadcastVia method does, through the application
// that its ctx carries:
//
//	err := broadcast.Via("reverb").Send(ctx, broadcast.Private("exports.42"), "export.progress", progress)
func Via(name string) *Broadcaster {
	return new(Broadcaster).Via(name)
}

// OnConnection starts a broadcaster that queues broadcasts on the queue
// connection named name, unless an event's BroadcastQueue names another.
func OnConnection(name string) *Broadcaster {
	return new(Broadcaster).OnConnection(name)
}

// OnQueue starts a broadcaster that queues broadcasts on the queue named
// name, unless an event's BroadcastQueue names another:
//
//	err := broadcast.OnQueue("exports").Send(ctx, broadcast.Private("exports.42"), "export.progress", progress)
func OnQueue(name string) *Broadcaster {
	return new(Broadcaster).OnQueue(name)
}
