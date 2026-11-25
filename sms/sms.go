// Package sms sends text messages through Telnyx, or into the log.
//
// A text message reaches a user who isn't reading their email, as a sign-in
// code or an urgent alert does. [To] names the recipient, and Send or Queue
// sends the text, through the application that ctx carries:
//
//	err := sms.To("+15555550123").Send(r, "Your sign-in code is 913642")
//	err := sms.To("+15555550123").Delay(5*time.Minute).Queue(ctx, "Your order shipped.")
//	err := sms.Use("alerts").To("+15555550123").Send(ctx, "The deploy finished.")
//
// Each send checks the message before any sender runs, so an invalid
// number, an empty text, or a sender ID with control characters fails the
// send. Laravel doesn't count or split the text. The SMS_SENDER variable
// selects the default sender, which must exist when the application
// starts. A missing Telnyx key fails when you send, not at startup.
package sms

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/queue"
)

// A Sender sends checked text messages to a provider, such as Telnyx, or
// records them, as smstest.Fake does.
type Sender interface {
	// Send sends the message and returns once the provider accepts it.
	Send(ctx context.Context, message Message) error
}

// A QueueRecorder is a sender that records queued messages in place of
// queueing them, as smstest.Fake does. Inside a transaction, the texter
// records the message once the transaction commits, as it would queue it.
type QueueRecorder interface {
	RecordQueued(ctx context.Context, message QueuedMessage) error
}

// A QueuedMessage is a checked message on its way to the queue, and where
// it goes.
type QueuedMessage struct {
	Message
	// Sender names the sender that sends the message once a worker takes
	// it.
	Sender string
	// Connection and Queue are where the delivery job goes. Empty means
	// the queue's default connection, and that connection's default queue.
	Connection string
	Queue      string
	// Delay is how long the message waits before a worker may send it.
	Delay time.Duration
}

// QueueFunc pushes a queued message to the queue, as [Options.Queue].
// encoded is the message as JSON, which the job stores.
type QueueFunc func(ctx context.Context, message QueuedMessage, encoded []byte) error

// Options describe a [Texter].
type Options struct {
	// Config is the SMS configuration. The texter has a log sender, a
	// telnyx sender, and a Telnyx sender for each of Config.Senders.
	Config config.SMS
	// Queue pushes the messages that [Texter.Queue] queues. laravel.New
	// sets it. Nil means Queue fails.
	Queue QueueFunc
	// Logger receives the log sender's lines and a debug line for each
	// message sent. Nil means [slog.Default].
	Logger *slog.Logger
}

// A Texter sends text messages to one number. Each of its methods that
// chooses returns a copy and leaves the one it's called on as it was, so
// one texter can be shared freely. Start one with [To] or [Use].
type Texter struct {
	// app is nil in a texter that [To] or [Use] started, until a ctx
	// gives it the application's.
	app *app
	// name is the sender to send through, or "" for the default.
	name string

	to, from  string
	placement placement
}

type placement struct {
	connection, queue string
	delay             time.Duration
}

// app is what every texter of an application shares.
type app struct {
	config  config.SMS
	senders map[string]Sender
	fake    fake.Slot[Sender]
	queue   QueueFunc
	logger  *slog.Logger
}

// New returns a texter that sends through the sender that
// Config.Sender names. It fails when no sender has that name, and the
// texter it returns then fails each send.
func New(options Options) (*Texter, error) {
	cfg := options.Config
	logger := cmp.Or(options.Logger, slog.Default())
	senders := map[string]Sender{
		"log":    LogSender{Logger: logger},
		"telnyx": Telnyx{Settings: cfg.Telnyx},
	}
	for name, settings := range cfg.Senders {
		senders[name] = Telnyx{Settings: settings}
	}
	t := &Texter{
		app:  &app{config: cfg, senders: senders, queue: options.Queue, logger: logger},
		name: cmp.Or(cfg.Sender, "log"),
	}
	if _, ok := senders[t.name]; !ok {
		return t, fmt.Errorf("laravel: SMS_SENDER is set to %q, which isn't a sender: use one of %s", t.name, names(senders))
	}

	return t, nil
}

func names(senders map[string]Sender) string {
	return strings.Join(slices.Sorted(maps.Keys(senders)), ", ")
}

// To returns a texter that sends to number, through the application's
// default sender:
//
//	err := sms.To(customer.Phone).Send(r, fmt.Sprintf("Order #%d has shipped.", order.ID))
func To(number string) *Texter {
	return new(Texter).To(number)
}

// Use returns a texter that sends through the application's sender named
// name, such as "alerts", in place of the default:
//
//	err := sms.Use("alerts").To("+15555550123").Send(ctx, "The deploy finished.")
func Use(name string) *Texter {
	return new(Texter).Use(name)
}

// To returns a texter that sends to number, a phone number in E.164 form,
// such as +15555550123. Spaces, dashes, dots, and parentheses are removed,
// so +1 (555) 555-0123 works too.
func (t *Texter) To(number string) *Texter {
	c := *t
	c.to = number

	return &c
}

// Use returns a texter that sends through the sender named name. Sending
// panics when the application has no sender named name, since a misspelled
// name is a mistake in the program.
func (t *Texter) Use(name string) *Texter {
	c := *t
	c.name = name

	return &c
}

// From returns a texter whose messages come from this number, short code,
// or alphanumeric sender ID, in place of the sender's number and SMS_FROM.
func (t *Texter) From(from string) *Texter {
	c := *t
	c.from = from

	return &c
}

// OnConnection returns a texter whose [Texter.Queue] pushes to the queue
// connection named name, in place of SMS_QUEUE_CONNECTION.
func (t *Texter) OnConnection(name string) *Texter {
	c := *t
	c.placement.connection = name

	return &c
}

// OnQueue returns a texter whose [Texter.Queue] pushes to the queue named
// name, in place of SMS_QUEUE.
func (t *Texter) OnQueue(name string) *Texter {
	c := *t
	c.placement.queue = name

	return &c
}

// Delay returns a texter whose [Texter.Queue] holds the message for d
// before a worker may send it. Send doesn't wait.
func (t *Texter) Delay(d time.Duration) *Texter {
	c := *t
	c.placement.delay = d

	return &c
}

// bind returns t with the senders of the application that ctx carries,
// when t has none yet. function names the exported function that needed
// them, for the panic when ctx carries no application.
func (t *Texter) bind(ctx context.Context, function string) *Texter {
	if t.app != nil {
		return t
	}
	application := scope.Get[interface{ SMS() *Texter }](ctx, function).SMS()
	c := *t
	c.app = application.app
	if c.name == "" {
		c.name = application.name
	}

	return &c
}

// Fake makes sender send every message, in place of every sender, from
// now on, after the texter has checked it. It reports false, and changes
// nothing, when the texter has a fake already. smstest.New calls it.
func (t *Texter) Fake(sender Sender) bool {
	return t.app.fake.Set(sender)
}

// sender returns the sender that t sends through: the fake, when there is
// one. It panics when there's no sender with t's name.
func (t *Texter) sender() Sender {
	sender, ok := t.app.senders[t.name]
	if fake, faked := t.app.fake.Get(); faked && ok {
		return fake
	}
	if !ok {
		panic(fmt.Sprintf("sms: there's no sender named %q: use one of %s", t.name, names(t.app.senders)))
	}

	return sender
}

// Send checks the message and sends it now, and returns once the provider
// accepts it:
//
//	err := sms.To("+15555550123").Send(r, "Your sign-in code is 913642")
//
// Send doesn't wait for a database transaction to commit. It fails when
// the number or the text is invalid, or the provider fails or refuses the
// message. It panics when ctx doesn't carry the application.
func (t *Texter) Send(ctx context.Context, text string) error {
	return t.bind(ctx, "sms.Send").send(ctx, "", text)
}

// send checks the text and sends it now, with id as its idempotency key,
// or a new one when id is empty.
func (t *Texter) send(ctx context.Context, id, text string) error {
	sender := t.sender()
	message, err := t.message(id, text)
	if err != nil {
		return err
	}

	return t.deliver(ctx, t.name, sender, message)
}

// Queue checks the message now and queues it, so a queue worker sends it,
// and retries it when the provider fails:
//
//	err := sms.To("+15555550123").OnQueue("sms").Delay(5*time.Minute).Queue(r, "Your order shipped.")
//
// The job holds the message encrypted with the application key, so it may
// hold a sign-in code, and it waits for the current database transaction
// to commit. It tries three times, ten seconds and then a minute apart,
// and every try sends the provider the same idempotency key, so a retry
// doesn't text the recipient twice. It fails without another try when the
// provider refuses the message for good, as a [*RejectedError] reports.
//
// Queue fails when the number or the text is invalid, or the job can't be
// pushed. It panics when ctx doesn't carry the application.
func (t *Texter) Queue(ctx context.Context, text string) error {
	t = t.bind(ctx, "sms.Queue")
	sender := t.sender()
	message, err := t.message("", text)
	if err != nil {
		return err
	}
	queued := QueuedMessage{
		Message:    message,
		Sender:     t.name,
		Connection: cmp.Or(t.placement.connection, t.app.config.QueueConnection),
		Queue:      cmp.Or(t.placement.queue, t.app.config.Queue),
		Delay:      t.placement.delay,
	}

	if recorder, ok := sender.(QueueRecorder); ok {
		return db.AfterCommit(ctx, func(ctx context.Context) error { return recorder.RecordQueued(ctx, queued) })
	}
	if t.app.queue == nil {
		return errors.New("sms: Queue needs Options.Queue, which laravel.New sets")
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("sms: the message can't be queued: %w", err)
	}

	return t.app.queue(ctx, queued, encoded)
}

// Deliver sends a message that [Texter.Queue] queued, through the sender
// named sender. The queue's worker calls it with the encoded message.
func (t *Texter) Deliver(ctx context.Context, sender string, encoded []byte) error {
	var message Message
	if err := json.Unmarshal(encoded, &message); err != nil {
		return fmt.Errorf("sms: the queued message doesn't decode: %w", err)
	}
	s, ok := t.app.senders[sender]
	if !ok {
		return fmt.Errorf("sms: there's no sender named %q to send a queued message: use one of %s", sender, names(t.app.senders))
	}

	return t.deliver(ctx, sender, s, message)
}

// message checks the text for t's number, from the message's own sender
// ID, else the sender's, else SMS_FROM. An empty id means a new one.
func (t *Texter) message(id, text string) (Message, error) {
	from := t.from
	if from == "" {
		from = t.app.config.From
		if settings, ok := t.app.config.Senders[t.name]; ok && settings.From != "" {
			from = settings.From
		} else if t.name == "telnyx" && t.app.config.Telnyx.From != "" {
			from = t.app.config.Telnyx.From
		}
	}

	return check(Message{ID: cmp.Or(id, queue.NewID()), From: from, To: t.to, Text: text})
}

func (t *Texter) deliver(ctx context.Context, name string, sender Sender, message Message) error {
	ctx, span := startSend(ctx, name, sender, message)
	err := sender.Send(ctx, message)
	if span != nil {
		telemetry.End(span, err)
	}
	if err != nil {
		return err
	}
	t.app.logger.DebugContext(ctx, "SMS sent", "sender", name, "id", message.ID)

	return nil
}
