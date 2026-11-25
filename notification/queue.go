package notification

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"go.laravel.com/mail"
)

// A QueuedMessage is a message on a package channel on its way to the
// queue, and where it goes.
type QueuedMessage struct {
	// Channel names the channel that sends the message.
	Channel string
	// Data is the route and the message as JSON, which [Notifier.Deliver]
	// takes back.
	Data []byte
	// Connection and Queue are where the delivery job goes. Empty means
	// the queue's default connection, and that connection's default queue.
	Connection string
	Queue      string
	// Delay is how long the message waits before a worker may send it.
	Delay time.Duration
}

// QueueFunc pushes a queued message to the queue, as [Options.Queue].
type QueueFunc func(ctx context.Context, message QueuedMessage) error

// OnConnection returns a notifier whose [Notifier.Queue] pushes to the
// queue connection named name.
func (n *Notifier) OnConnection(name string) *Notifier {
	c := *n
	c.placement.connection = name

	return &c
}

// OnQueue returns a notifier whose [Notifier.Queue] pushes to the queue
// named name.
func (n *Notifier) OnQueue(name string) *Notifier {
	c := *n
	c.placement.queue = name

	return &c
}

// Delay returns a notifier whose [Notifier.Queue] holds each message for d
// before a worker may send it. Send doesn't wait.
func (n *Notifier) Delay(d time.Duration) *Notifier {
	c := *n
	c.placement.delay = d

	return &c
}

// Deliver sends a message that [Notifier.Queue] queued, on the channel
// named channel. The queue's worker calls it. It fails when no channel has
// the name, such as one that a deploy renamed while messages waited.
func (n *Notifier) Deliver(ctx context.Context, channel string, data []byte) error {
	c, ok := n.app.channels[channel]
	if !ok {
		return fmt.Errorf("notification: there's no channel named %q to send a queued message", channel)
	}

	return c.deliver(ctx, data)
}

// queueDelivery queues one notifiable's message on one channel.
func (n *Notifier) queueDelivery(ctx context.Context, d delivery) error {
	p := n.placement
	if email, ok := d.message.(*mail.Email); ok {
		return n.app.mailer.OnConnection(p.connection).OnQueue(p.queue).Delay(p.delay).QueueEmail(ctx, email)
	}
	if n.app.queue == nil {
		return errors.New("notification: Queue needs Options.Queue, which laravel.New sets")
	}
	data, err := d.channel.encode(d.route, d.message)
	if err != nil {
		return fmt.Errorf("the %s message can't be queued: %w", d.channel.name, err)
	}

	return n.app.queue(ctx, QueuedMessage{
		Channel:    d.channel.name,
		Data:       data,
		Connection: cmp.Or(p.connection, d.channel.connection),
		Queue:      cmp.Or(p.queue, d.channel.queue),
		Delay:      p.delay,
	})
}
