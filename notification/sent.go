package notification

import (
	"fmt"
	"strings"

	"go.laravel.com/mail"
)

// A Recorder receives notifications in place of their channels, such as
// notificationtest.Fake. A notifier with one still builds, renders, and
// validates every message, so a template error fails as it would in a real
// send. A notification queued inside a transaction reaches the recorder
// once the transaction commits, as it would reach the queue.
type Recorder interface {
	// Record receives one notifiable's messages. Requests may record at
	// the same time.
	Record(sent Sent)
}

// Sent is a notification as one notifiable received it, with the message
// each channel built.
type Sent struct {
	// Notification is the notification, such as an InvoicePaid.
	Notification any
	// Notifiable is the notifiable that received it.
	Notifiable any
	// Mail is the rendered email, or nil when the notifiable received no
	// email.
	Mail *mail.Email
	// Messages are the messages on package channels that the notifiable
	// received, in order.
	Messages []any
	// Queued reports whether the notification was queued, with
	// [Notifier.Queue], rather than sent.
	Queued bool

	deliveries []delivery
}

// To reports whether notifiable is the one that received this notification.
// Notifiables are told apart by their address and routes on the channels
// the notification used, so two that return the same ones count as one.
func (s Sent) To(notifiable any) bool {
	for _, delivery := range s.deliveries {
		route, ok := delivery.channel.route(notifiable)
		if !ok || route != delivery.route {
			return false
		}
	}

	return len(s.deliveries) > 0
}

// String describes the notification and where each message went, for test
// failures.
func (s Sent) String() string {
	var channels []string
	for _, delivery := range s.deliveries {
		if email, ok := delivery.message.(*mail.Email); ok {
			channels = append(channels, fmt.Sprintf("mail to %s: %q", delivery.route, email.Subject))
			continue
		}
		channels = append(channels, fmt.Sprintf("%s to %v: %+v", delivery.channel.name, delivery.route, delivery.message))
	}

	queued := ""
	if s.Queued {
		queued = " (queued)"
	}

	return fmt.Sprintf("%T%s by %s", s.Notification, queued, strings.Join(channels, " and "))
}
