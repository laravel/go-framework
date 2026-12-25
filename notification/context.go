package notification

import (
	"context"
	"time"

	"go.laravel.com/internal/scope"
)

// Send delivers notification immediately to each recipient using the
// application's [Notifier], as [Notifier.Send] does:
//
//	err := notification.Send(r, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// Send panics if ctx does not carry an application scope, such as
// [context.Background].
func Send[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	return new(Notifier).bind(ctx, "notification.Send").Send(ctx, notification, notifiables...)
}

// Queue enqueues notification for each recipient using the application's
// [Notifier], as [Notifier.Queue] does:
//
//	err := notification.Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// Queue panics if ctx does not carry an application scope.
func Queue[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	return new(Notifier).bind(ctx, "notification.Queue").Queue(ctx, notification, notifiables...)
}

// SendAll delivers notification immediately to each element of a slice when
// the notification expects pointer recipients, such as a slice of models
// returned by a database query:
//
//	users, err := model.Query[models.User]().Get(r)
//	err = notification.SendAll(r, notifications.WeeklyDigest{}, users)
//
// SendAll panics if ctx does not carry an application scope.
func SendAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return new(Notifier).bind(ctx, "notification.SendAll").SendAll(ctx, notification, notifiables)
}

// QueueAll enqueues notification for each element of a slice when the
// notification expects pointer recipients, such as a slice of models returned
// by a database query:
//
//	users, err := model.Query[models.User]().Get(r)
//	err = notification.QueueAll(r, notifications.WeeklyDigest{}, users)
//
// QueueAll panics if ctx does not carry an application scope.
func QueueAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return new(Notifier).bind(ctx, "notification.QueueAll").QueueAll(ctx, notification, notifiables)
}

// OnConnection returns an unbound [Notifier] whose [Notifier.Queue] pushes
// jobs to the queue connection named name. The application scope is resolved
// from ctx when a send or queue method is called:
//
//	err := notification.OnConnection("redis").Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
func OnConnection(name string) *Notifier {
	return new(Notifier).OnConnection(name)
}

// OnQueue returns an unbound [Notifier] whose [Notifier.Queue] pushes jobs to
// the queue named name. The application scope is resolved from ctx when a send
// or queue method is called:
//
//	err := notification.OnQueue("notifications").Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
func OnQueue(name string) *Notifier {
	return new(Notifier).OnQueue(name)
}

// Delay returns an unbound [Notifier] whose [Notifier.Queue] delays delivery
// by d. The application scope is resolved from ctx when a send or queue method
// is called:
//
//	err := notification.Delay(10*time.Minute).Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
func Delay(d time.Duration) *Notifier {
	return new(Notifier).Delay(d)
}

// Locale returns an unbound [Notifier] that writes every message in the
// language locale. The application scope is resolved from ctx when a send or
// queue method is called:
//
//	err := notification.Locale("es").Queue(r, notifications.InvoicePaid{Invoice: invoice}, customer)
func Locale(locale string) *Notifier {
	return new(Notifier).Locale(locale)
}

// bind returns n with the application that ctx carries, when n has none
// yet. function names the exported function that needed it, for the panic
// when ctx carries no application.
func (n *Notifier) bind(ctx context.Context, function string) *Notifier {
	if n.app != nil {
		return n
	}
	c := *n
	c.app = scope.Get[interface{ Notifier() *Notifier }](ctx, function).Notifier().app

	return &c
}
