// Package notification tells users that something happened, such as a paid
// invoice, by email and on channels that packages add, such as Discord.
//
// A notification is a type with a Messages method, which builds what one
// notifiable receives. The notifiable is the method's argument, such as a
// user:
//
//	type InvoicePaid struct {
//		Invoice models.Invoice
//	}
//
//	func (n InvoicePaid) Messages(user *models.User) (notification.Messages, error) {
//		return notification.Messages{
//			Mail: mail.Message{Subject: fmt.Sprintf("Invoice #%d is paid", n.Invoice.ID)},
//		}, nil
//	}
//
// [Send] delivers it to each notifiable through the application's
// [Notifier]:
//
//	err := notification.Send(r, notifications.InvoicePaid{Invoice: invoice}, customer)
package notification

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/mail"
)

// A Notification builds the messages that each notifiable of type N
// receives, such as a *models.User. A type may be a notification for
// several notifiable types only through separate types, since Go has one
// Messages method per type.
type Notification[N any] interface {
	// Messages returns what notifiable receives. It runs once for each
	// notifiable, before anything is sent, in the code that sends the
	// notification. An error stops the send before any message goes out.
	Messages(notifiable N) (Messages, error)
}

// Messages are what one notifiable receives from a notification, one
// message for each channel. A zero field sends nothing on its channel, so
// a notification picks each notifiable's channels by leaving fields out.
type Messages struct {
	// Mail is the email, which goes to the notifiable's
	// [mail.Recipient] address. The mailable doesn't name a recipient.
	Mail mail.Mailable
	// Channels are messages on channels that packages add, such as a
	// Discord message. The [Channel] registered for each message's type
	// sends it.
	Channels []any
}

// Routes is a notifiable that isn't one of your types: the addresses to
// send one notification to on demand, by channel name, such as an
// operations mailbox:
//
//	notification.Routes{"mail": mail.Address{Email: "ops@example.com"}}
//
// The value for a package channel has the channel's route type, such as
// the webhook URL for a Discord channel.
type Routes map[string]any

// A Notifier sends notifications on their channels. The application builds
// one, which [Send] and [Queue] use. Build one yourself with [New].
//
// Each method that chooses where and when a queued notification goes
// returns a copy, so one notifier can be shared freely. [OnConnection],
// [OnQueue], and [Delay] start one that sends through the application
// that the ctx of its Send or Queue carries.
type Notifier struct {
	// app is nil in a notifier that [OnConnection], [OnQueue], or [Delay]
	// started, until a ctx gives it the application's.
	app       *app
	placement placement
}

// app is what every notifier of an application shares.
type app struct {
	mailer   *mail.Mailer
	channels map[string]Channel
	byType   map[reflect.Type]Channel
	recorder fake.Slot[Recorder]
	queue    QueueFunc
}

type placement struct {
	connection, queue string
	delay             time.Duration
}

// Options describe a [Notifier].
type Options struct {
	// Mailer sends notification email.
	Mailer *mail.Mailer
	// Channels are the channels that packages add, such as Discord.
	Channels []Channel
	// Queue pushes a message on a package channel that [Notifier.Queue]
	// queues. laravel.New sets it. Nil means Queue fails for package
	// channels.
	Queue QueueFunc
}

// New returns the notifier that options describe. It fails when two
// channels share a name or a message type.
func New(options Options) (*Notifier, error) {
	n := &app{
		mailer:   options.Mailer,
		channels: map[string]Channel{},
		byType:   map[reflect.Type]Channel{},
		queue:    options.Queue,
	}
	n.channels[mailChannel] = n.newMailChannel()

	var errs []error
	for _, channel := range options.Channels {
		switch {
		case channel.name == "":
			errs = append(errs, errors.New("notification: a channel has no name: build channels with notification.NewChannel"))
		case n.channels[channel.name].name != "":
			errs = append(errs, fmt.Errorf("notification: two channels are named %q", channel.name))
		case n.byType[channel.message].name != "":
			errs = append(errs, fmt.Errorf("notification: the channels %q and %q both send %s", n.byType[channel.message].name, channel.name, channel.message))
		default:
			n.channels[channel.name] = channel
			n.byType[channel.message] = channel
		}
	}

	return &Notifier{app: n}, errors.Join(errs...)
}

// Fake makes r receive every notification in place of its channels, from
// now on, once the notifier has built and rendered its messages. It
// reports false, and changes nothing, when the notifier has a fake
// already. notificationtest.New calls it.
func (n *Notifier) Fake(r Recorder) bool {
	return n.app.recorder.Set(r)
}

// Send delivers notification to each notifiable:
//
//	err := notifier.Send(ctx, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// It builds every message for every notifiable before it sends any, so a
// message that fails to build or render sends nothing. Then it sends the
// messages in order, each notifiable's email first, and waits for each
// provider to accept each one. If a provider fails, Send stops and returns
// its error, and the messages before it stay sent.
//
// Send panics when a notifiable can't receive a message its notification
// built, such as an email to a type that isn't a [mail.Recipient], or when
// no channel sends a message's type.
func (n *Notifier) Send[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	n = n.bind(ctx, "notification.Notifier.Send")
	outgoing, err := prepareAll(ctx, n.app, notification, notifiables)
	if err != nil {
		return err
	}

	if recorder, ok := n.app.recorder.Get(); ok {
		for _, sent := range outgoing {
			recorder.Record(sent)
		}

		return nil
	}

	for _, sent := range outgoing {
		for _, delivery := range sent.deliveries {
			if err := delivery.channel.send(ctx, delivery.route, delivery.message); err != nil {
				return fmt.Errorf("notification: %T on %s: %w", notification, delivery.channel.name, err)
			}
		}
	}

	return nil
}

// Queue builds every message for every notifiable now, as [Notifier.Send]
// does, then queues one job for each notifiable and channel, so a queue
// worker sends them:
//
//	err := notifier.OnQueue("notifications").Queue(ctx, notifications.InvoicePaid{Invoice: invoice}, customer)
//
// Email goes through [mail.Mailer.QueueEmail], to MAIL_QUEUE_CONNECTION
// and MAIL_QUEUE unless [Notifier.OnConnection] or [Notifier.OnQueue]
// names others. Text messages go to SMS_QUEUE_CONNECTION and SMS_QUEUE
// the same way. A message on a package channel is stored as JSON,
// encrypted with the application key, and goes to the connection and
// queue that [Channel.OnConnection] and [Channel.OnQueue] name, or the
// default connection and its default queue, unless the notification
// names others. Each job tries three times,
// ten seconds and then a minute apart, and fails without another try when
// the channel's error has a Permanent() bool method that reports true.
//
// When a job can't be queued, Queue returns its error, and the jobs before
// it stay queued.
func (n *Notifier) Queue[N any](ctx context.Context, notification Notification[N], notifiables ...N) error {
	n = n.bind(ctx, "notification.Notifier.Queue")
	outgoing, err := prepareAll(ctx, n.app, notification, notifiables)
	if err != nil {
		return err
	}

	if recorder, ok := n.app.recorder.Get(); ok {
		return db.AfterCommit(ctx, func(context.Context) error {
			for _, sent := range outgoing {
				sent.Queued = true
				recorder.Record(sent)
			}

			return nil
		})
	}

	for _, sent := range outgoing {
		for _, delivery := range sent.deliveries {
			if err := n.queueDelivery(ctx, delivery); err != nil {
				return fmt.Errorf("notification: %T on %s: %w", notification, delivery.channel.name, err)
			}
		}
	}

	return nil
}

// SendAll delivers notification to each element of a slice when the
// notification's Messages method takes a pointer, such as a slice of models
// returned by a query.
func (n *Notifier) SendAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return n.Send(ctx, notification, pointers(notifiables)...)
}

// QueueAll queues notification for each element of a slice when the
// notification's Messages method takes a pointer, such as a slice of models
// returned by a query.
func (n *Notifier) QueueAll[N any](ctx context.Context, notification Notification[*N], notifiables []N) error {
	return n.Queue(ctx, notification, pointers(notifiables)...)
}

func pointers[N any](items []N) []*N {
	ptrs := make([]*N, len(items))
	for i := range items {
		ptrs[i] = &items[i]
	}

	return ptrs
}

func prepareAll[N any](ctx context.Context, n *app, notification Notification[N], notifiables []N) ([]Sent, error) {
	var outgoing []Sent
	for _, notifiable := range notifiables {
		messages, err := notification.Messages(notifiable)
		if err != nil {
			return nil, fmt.Errorf("notification: %T for %T: %w", notification, notifiable, err)
		}

		sent, err := n.prepare(ctx, notification, notifiable, messages)
		if err != nil {
			return nil, fmt.Errorf("notification: %T for %T: %w", notification, notifiable, err)
		}
		if len(sent.deliveries) > 0 {
			outgoing = append(outgoing, sent)
		}
	}

	return outgoing, nil
}

// prepare builds and checks the messages one notifiable receives, and
// pairs each with the notifiable's route on its channel. Channels without
// a route for the notifiable are left out.
func (n *app) prepare(ctx context.Context, notification, notifiable any, messages Messages) (Sent, error) {
	sent := Sent{Notification: notification, Notifiable: notifiable}

	if messages.Mail != nil {
		channel := n.channels[mailChannel]
		if route := channel.routeOf(notifiable); route != nil {
			email, err := n.render(ctx, messages.Mail, route.(mail.Address))
			if err != nil {
				return Sent{}, err
			}
			sent.Mail = email
			sent.deliveries = append(sent.deliveries, delivery{channel: channel, route: route, message: email})
		}
	}

	for _, message := range messages.Channels {
		channel, ok := n.byType[reflect.TypeOf(message)]
		if !ok {
			panic(fmt.Sprintf("notification: no channel sends %T: register the channel's package, or add the channel to Options.NotificationChannels", message))
		}
		route := channel.routeOf(notifiable)
		if route == nil {
			continue
		}
		if err := channel.validate(message); err != nil {
			return Sent{}, fmt.Errorf("the %s message: %w", channel.name, err)
		}
		sent.Messages = append(sent.Messages, message)
		sent.deliveries = append(sent.deliveries, delivery{channel: channel, route: route, message: message})
	}

	return sent, nil
}

// A delivery is one built message on its way to one notifiable's route on
// one channel.
type delivery struct {
	channel Channel
	route   any
	message any
}
