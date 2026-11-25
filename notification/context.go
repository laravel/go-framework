package notification

import (
	"context"
	"time"

	"go.laravel.com/internal/scope"
)

// from returns the notifier of the application that ctx carries. function
// names the exported function that needed it, for the panic.
func from(ctx context.Context, function string) *Notifier {
	return scope.Get[interface{ Notifier() *Notifier }](ctx, function).Notifier()
}

// Send delivers notification to each notifiable through the notifier of
// the application that ctx carries, as [Notifier.Send] does:
//
//	err := notification.Send(r, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// It panics when ctx doesn't carry the application, such as
// context.Background().
func Send[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	return new(Notifier).bind(ctx, "notification.Send").Send(ctx, notification, notifiables...)
}

// Queue queues notification for each notifiable through the notifier of
// the application that ctx carries, as [Notifier.Queue] does:
//
//	err := notification.Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// It panics when ctx doesn't carry the application.
func Queue[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	return new(Notifier).bind(ctx, "notification.Queue").Queue(ctx, notification, notifiables...)
}

// SendAll delivers notification to each element of a slice when the
// notification's Messages method takes a pointer, such as a slice of models
// returned by a query:
//
//	users, err := model.Query[models.User]().Get(r)
//	err = notification.SendAll(r, notifications.WeeklyDigest{}, users)
//
// It panics when ctx doesn't carry the application.
func SendAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return new(Notifier).bind(ctx, "notification.SendAll").SendAll(ctx, notification, notifiables)
}

// QueueAll queues notification for each element of a slice when the
// notification's Messages method takes a pointer, such as a slice of models
// returned by a query:
//
//	users, err := model.Query[models.User]().Get(r)
//	err = notification.QueueAll(r, notifications.WeeklyDigest{}, users)
//
// It panics when ctx doesn't carry the application.
func QueueAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return new(Notifier).bind(ctx, "notification.QueueAll").QueueAll(ctx, notification, notifiables)
}

// OnConnection starts a notifier whose [Notifier.Queue] pushes to the
// queue connection named name, through the application that the ctx of its
// Send or Queue carries:
//
//	err := notification.OnQueue("notifications").Delay(10*time.Minute).Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
func OnConnection(name string) *Notifier {
	return new(Notifier).OnConnection(name)
}

// OnQueue starts a notifier whose [Notifier.Queue] pushes to the queue
// named name, as [OnConnection] does.
func OnQueue(name string) *Notifier {
	return new(Notifier).OnQueue(name)
}

// Delay starts a notifier whose [Notifier.Queue] holds each message for d
// before a worker may send it, as [OnConnection] does.
func Delay(d time.Duration) *Notifier {
	return new(Notifier).Delay(d)
}

// bind returns n with the application that ctx carries, when n has none
// yet. function names the exported function that needed it, for the panic
// when ctx carries no application.
func (n *Notifier) bind(ctx context.Context, function string) *Notifier {
	if n.app != nil {
		return n
	}
	c := *n
	c.app = from(ctx, function).app

	return &c
}
