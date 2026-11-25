// Package broadcast sends an application's events to the browser over
// WebSockets, so a page updates when an order ships or a teammate joins a
// room.
//
// An event broadcasts when it has a BroadcastOn method that names its
// channels. Its JSON encoding is the payload that subscribers receive:
//
//	type OrderShipped struct {
//		OrderID        int64  `json:"order_id"`
//		TrackingNumber string `json:"tracking_number"`
//		InternalNote   string `json:"-"`
//	}
//
//	func (e OrderShipped) BroadcastOn() []broadcast.Channel {
//		return []broadcast.Channel{broadcast.Private(fmt.Sprintf("orders.%d", e.OrderID))}
//	}
//
// Dispatching the event with event.Dispatch broadcasts it through the
// application's [Broadcaster], which publishes through a [Reverb] server:
//
//	err := event.Dispatch(r, OrderShipped{OrderID: 42, TrackingNumber: "TRACK-123"})
//
// [Send] broadcasts a message that isn't an event. A broadcast goes through
// the application's queue: a job publishes it, and tries again when the
// server is down. An event with a BroadcastNow method that returns true,
// and [SendNow], publish before the call returns instead, and return the
// server's error. [ToOthers] leaves
// out the browser tab that sent the request.
// The routing package's Channels decides who may subscribe to private and
// presence channels.
package broadcast

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
)

// A Channel is a channel to broadcast on. [Public], [Private], and
// [Presence] make one from its name, which leaves out the private- or
// presence- prefix, such as orders.42.
//
// A name holds ASCII letters, digits, and _ - = @ , . ;, and the name with
// its prefix may be up to 200 bytes. A broadcast to an invalid channel
// fails.
type Channel struct {
	kind Kind
	name string
}

// Kind says who may subscribe to a [Channel].
type Kind int

const (
	// PublicChannel lets anyone subscribe.
	PublicChannel Kind = iota
	// PrivateChannel lets only those subscribe whom the application
	// authorizes.
	PrivateChannel
	// PresenceChannel authorizes subscribers as PrivateChannel does, and
	// tells each of them who else is subscribed.
	PresenceChannel
)

// Public returns the channel name that anyone may subscribe to.
func Public(name string) Channel {
	return Channel{PublicChannel, name}
}

// Private returns the private channel name, such as orders.42, whose
// subscribers the application authorizes.
func Private(name string) Channel {
	return Channel{PrivateChannel, name}
}

// Presence returns the presence channel name, such as teams.7, which
// tells each authorized subscriber who else is subscribed.
func Presence(name string) Channel {
	return Channel{PresenceChannel, name}
}

// Kind returns who may subscribe to the channel.
func (c Channel) Kind() Kind {
	return c.kind
}

// Name returns the channel's name, without its prefix.
func (c Channel) Name() string {
	return c.name
}

// String returns the name subscribers use, with its prefix, such as
// private-orders.42.
func (c Channel) String() string {
	switch c.kind {
	case PrivateChannel:
		return "private-" + c.name
	case PresenceChannel:
		return "presence-" + c.name
	}

	return c.name
}

// MarshalText returns the channel's name with its prefix, as
// [Channel.String] does, so a channel encodes as a JSON string.
func (c Channel) MarshalText() ([]byte, error) {
	return []byte(c.String()), nil
}

// UnmarshalText reads a channel from its name with its prefix, such as
// private-orders.42. It fails for a name that [Channel.Validate] rejects.
func (c *Channel) UnmarshalText(text []byte) error {
	name := string(text)
	if private, ok := strings.CutPrefix(name, "private-"); ok {
		*c = Private(private)
	} else if presence, ok := strings.CutPrefix(name, "presence-"); ok {
		*c = Presence(presence)
	} else {
		*c = Public(name)
	}

	return c.Validate()
}

// Validate reports whether the channel's name is one that subscribers can
// use.
func (c Channel) Validate() error {
	valid := c.name != "" && len(c.String()) <= 200 && !strings.ContainsFunc(c.name, func(r rune) bool {
		return !isAlphanumeric(r) && !strings.ContainsRune("_-=@,.;", r)
	})
	if !valid {
		return fmt.Errorf("broadcast: the channel %q must contain ASCII letters, digits, or _ - = @ , . ;, up to 200 bytes with its prefix", c.String())
	}

	return nil
}

func isAlphanumeric(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}

// An Event is an event that broadcasts. BroadcastOn returns the channels to
// publish it on, and an empty list skips the broadcast.
//
// The event's JSON encoding is its payload, so json tags rename fields and
// leave them out. An event may also have any of these methods:
//
//	BroadcastAs() string   // the name subscribers listen for, instead of the type's name
//	BroadcastWith() any    // the payload, instead of the event itself
//	BroadcastWhen() bool   // false skips this broadcast
//	BroadcastVia() string  // the connection to publish through, instead of the default
//	BroadcastNow() bool    // true publishes at once, without the queue
//	BroadcastQueue() (connection, queue string) // where its job goes, or "" for the default
//	BroadcastProps() any   // new values for the Inertia live props that listen for it, by prop path
//
// The payload must encode as a JSON object, which every subscriber
// receives, so it should hold only what each of them may see. The values
// that BroadcastProps returns travel in the payload under __inertia, as
// {"__inertia":{"props":{...}}}, so a payload with an __inertia field
// fails to broadcast, and an empty object adds nothing.
type Event interface {
	BroadcastOn() []Channel
}

// A Message is one broadcast on its way to subscribers, which a
// [Connection] publishes. It encodes as JSON, without its Event, so a
// connection may store it and publish it later.
type Message struct {
	// Event is the event that broadcast, or nil for a message that
	// [Broadcaster.Send] sent, or one decoded from JSON.
	Event any `json:"-"`
	// Name is the event name that subscribers listen for.
	Name string `json:"name"`
	// Channels are the channels to publish on.
	Channels []Channel `json:"channels"`
	// Data is the payload, a JSON object.
	Data jsontext.Value `json:"data"`
	// Socket is the socket to leave out, such as 123.456, or "".
	Socket string `json:"socket,omitzero"`
	// Connection names the connection the message publishes through.
	Connection string `json:"connection"`
}

// Payload returns the message's payload, decoded.
func (m Message) Payload() map[string]any {
	var payload map[string]any
	_ = json.Unmarshal(m.Data, &payload)

	return payload
}

// A QueuedMessage is a message on its way to the queue, and where the job
// that publishes it goes.
type QueuedMessage struct {
	Message
	// QueueConnection and Queue are where the job goes. Empty means the
	// queue's default connection, and that connection's default queue.
	QueueConnection string
	Queue           string
}

// QueueFunc pushes a job to the queue that publishes the message with
// [Broadcaster.Publish], as the broadcaster's Enqueue option does.
type QueueFunc func(ctx context.Context, message QueuedMessage) error

// A QueueRecorder is a fake connection that records queued messages in
// place of queueing them, as package broadcasttest's does. Inside a
// transaction, the broadcaster records a message once the transaction
// commits, as it would queue it.
type QueueRecorder interface {
	RecordQueued(ctx context.Context, message QueuedMessage) error
}

// A Connection publishes messages: [Reverb], [Log], [Discard], or a test's
// fake, such as the one package broadcasttest provides.
type Connection interface {
	Publish(ctx context.Context, message Message) error
}

// A Broadcaster publishes events and messages through its connections. The
// laravel package builds the application's from config.Broadcasting. Each
// of its methods that chooses returns a copy and leaves the one it's called
// on as it was, so one broadcaster can be shared freely, and its methods are
// safe for concurrent use.
type Broadcaster struct {
	// app is nil in a broadcaster that [Via], [OnConnection], or [OnQueue]
	// started, until a ctx gives it the application's.
	app *app
	// via, queueConnection, and queue are this broadcaster's choices. Empty
	// means the application's.
	via, queueConnection, queue string
}

// app is what every broadcaster of an application shares, such as the fake
// that a test installs.
type app struct {
	options Options
	fake    fake.Slot[Connection]
}

// Options configure the broadcaster that [New] returns.
type Options struct {
	// Default names the connection that broadcasts publish through, unless
	// an event's BroadcastVia or [Broadcaster.Via] names another.
	Default string
	// Connections are the connections, by name.
	Connections map[string]Connection
	// Enqueue pushes queued broadcasts to the queue. laravel.New sets it.
	// Nil publishes every broadcast at once.
	Enqueue QueueFunc
	// QueueConnection and Queue are where queued broadcasts go, unless an
	// event's BroadcastQueue or [Broadcaster.OnQueue] names another:
	// BROADCAST_QUEUE_CONNECTION and BROADCAST_QUEUE. Empty means the
	// queue's defaults.
	QueueConnection string
	Queue           string
}

// New returns a broadcaster that publishes through options.Connections.
func New(options Options) *Broadcaster {
	return &Broadcaster{app: &app{options: options}}
}

// Fake makes conn publish every broadcast in place of its connection, from
// now on, as a test's fake does. A fake that is a [QueueRecorder] records
// queued broadcasts in place of queueing them. Subscriptions are still
// authorized with the connection's credentials. It reports false, and
// changes nothing, when the broadcaster has a fake already.
// broadcasttest.New calls it.
func (b *Broadcaster) Fake(conn Connection) bool {
	return b.app.fake.Set(conn)
}

// Via returns a broadcaster that publishes through the connection named
// name, as an event's BroadcastVia method does.
func (b *Broadcaster) Via(name string) *Broadcaster {
	other := *b
	other.via = name

	return &other
}

// OnConnection returns a broadcaster that queues broadcasts on the queue
// connection named name, unless an event's BroadcastQueue names another.
func (b *Broadcaster) OnConnection(name string) *Broadcaster {
	other := *b
	other.queueConnection = name

	return &other
}

// OnQueue returns a broadcaster that queues broadcasts on the queue named
// name, unless an event's BroadcastQueue names another.
func (b *Broadcaster) OnQueue(name string) *Broadcaster {
	other := *b
	other.queue = name

	return &other
}

// bind returns b with the application that ctx carries, when b has none.
// function names the exported function that needed it, for the panic.
func (b *Broadcaster) bind(ctx context.Context, function string) *Broadcaster {
	if b.app != nil {
		return b
	}
	bound := *b
	bound.app = from(ctx, function).app

	return &bound
}

// connectionName is the connection b publishes through.
func (b *Broadcaster) connectionName() string {
	return cmp.Or(b.via, b.app.options.Default)
}

// queued returns message as b queues it.
func (b *Broadcaster) queued(message Message) QueuedMessage {
	return QueuedMessage{
		Message:         message,
		QueueConnection: cmp.Or(b.queueConnection, b.app.options.QueueConnection),
		Queue:           cmp.Or(b.queue, b.app.options.Queue),
	}
}

// Event queues event's broadcast, or publishes it at once when its
// BroadcastNow method returns true. It broadcasts nothing when its
// BroadcastWhen method returns false or it has no channels. It fails when a
// channel, the event's name, the payload, the socket to leave out, or the
// connection is invalid, and when the job can't be queued or the
// connection fails to publish.
func (b *Broadcaster) Event(ctx context.Context, event Event) error {
	b = b.bind(ctx, "broadcast.Broadcaster.Event")
	if conditional, ok := event.(interface{ BroadcastWhen() bool }); ok && !conditional.BroadcastWhen() {
		return nil
	}
	channels := event.BroadcastOn()
	if len(channels) == 0 {
		return nil
	}

	name := EventName(event)
	var payload any = event
	if shaped, ok := event.(interface{ BroadcastWith() any }); ok {
		payload = shaped.BroadcastWith()
	}
	connection := b.connectionName()
	if via, ok := event.(interface{ BroadcastVia() string }); ok {
		connection = via.BroadcastVia()
	}

	var props any
	if live, ok := event.(interface{ BroadcastProps() any }); ok {
		props = live.BroadcastProps()
	}
	message, err := b.message(ctx, connection, event, name, channels, payload, props)
	if err != nil {
		return err
	}
	if immediate, ok := event.(interface{ BroadcastNow() bool }); ok && immediate.BroadcastNow() {
		return b.Publish(ctx, message)
	}
	queued := b.queued(message)
	if placed, ok := event.(interface{ BroadcastQueue() (string, string) }); ok {
		connection, queue := placed.BroadcastQueue()
		queued.QueueConnection = cmp.Or(connection, queued.QueueConnection)
		queued.Queue = cmp.Or(queue, queued.Queue)
	}

	return b.enqueue(ctx, queued)
}

// Send queues a message that isn't an event, such as an export's progress,
// on channel. Subscribers listen for name and receive payload, which must
// encode as a JSON object:
//
//	err := broadcaster.Send(ctx, broadcast.Private("exports.42"), "export.progress", map[string]any{"percent": 75})
//
// It fails as [Broadcaster.Event] does.
func (b *Broadcaster) Send(ctx context.Context, channel Channel, name string, payload any) error {
	b = b.bind(ctx, "broadcast.Broadcaster.Send")
	message, err := b.message(ctx, b.connectionName(), nil, name, []Channel{channel}, payload, nil)
	if err != nil {
		return err
	}

	return b.enqueue(ctx, b.queued(message))
}

// SendNow publishes a message as [Broadcaster.Send] does, but at once,
// without the queue, and returns the connection's error.
func (b *Broadcaster) SendNow(ctx context.Context, channel Channel, name string, payload any) error {
	b = b.bind(ctx, "broadcast.Broadcaster.SendNow")
	message, err := b.message(ctx, b.connectionName(), nil, name, []Channel{channel}, payload, nil)
	if err != nil {
		return err
	}

	return b.Publish(ctx, message)
}

// Publish publishes a message through the connection it names, at once, as
// the job of a queued broadcast does. Event and Send prepare the messages.
func (b *Broadcaster) Publish(ctx context.Context, message Message) error {
	b = b.bind(ctx, "broadcast.Broadcaster.Publish")
	conn, err := b.connection(message.Connection)
	if err != nil {
		return err
	}
	if fake, ok := b.app.fake.Get(); ok {
		conn = fake
	}

	return conn.Publish(ctx, message)
}

func (b *Broadcaster) enqueue(ctx context.Context, queued QueuedMessage) error {
	if b.app.options.Enqueue == nil {
		return b.Publish(ctx, queued.Message)
	}
	fake, _ := b.app.fake.Get()
	if recorder, ok := fake.(QueueRecorder); ok {
		return db.AfterCommit(ctx, func(ctx context.Context) error { return recorder.RecordQueued(ctx, queued) })
	}

	return b.app.options.Enqueue(ctx, queued)
}

// message checks a broadcast and returns it as a message that leaves out
// the socket ctx names. Non-empty props join the payload for Inertia's live
// props.
func (b *Broadcaster) message(ctx context.Context, connection string, event any, name string, channels []Channel, payload, props any) (Message, error) {
	for _, channel := range channels {
		if err := channel.Validate(); err != nil {
			return Message{}, err
		}
	}
	if err := validateName(name); err != nil {
		return Message{}, err
	}
	// Sorted keys keep a map payload the same on every run.
	data, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return Message{}, fmt.Errorf("broadcast: the payload of %s doesn't encode as JSON: %w", name, err)
	}
	if len(data) == 0 || data[0] != '{' {
		return Message{}, fmt.Errorf("broadcast: the payload of %s must be a JSON object, not %s", name, data)
	}
	if props != nil {
		if data, err = withProps(name, data, props); err != nil {
			return Message{}, err
		}
	}
	socket, err := exceptedSocket(ctx)
	if err != nil {
		return Message{}, err
	}
	if _, err := b.connection(connection); err != nil {
		return Message{}, err
	}

	return Message{
		Event:      event,
		Name:       name,
		Channels:   channels,
		Data:       data,
		Socket:     socket,
		Connection: connection,
	}, nil
}

func (b *Broadcaster) connection(name string) (Connection, error) {
	conn, ok := b.app.options.Connections[name]
	if !ok {
		return nil, fmt.Errorf("broadcast: there's no connection named %q: add it to config.Broadcasting.Connections", name)
	}

	return conn, nil
}

// EventName returns the name that subscribers listen for event as: what
// its BroadcastAs method returns, or else its type's name, without its
// package, as in OrderShipped.
func EventName(event Event) string {
	if named, ok := event.(interface{ BroadcastAs() string }); ok {
		return named.BroadcastAs()
	}

	return typeName(event)
}

// inertiaKey is the payload key that holds the values of Inertia's live
// props, as {"props": {...}}, which Inertia's client reads.
const inertiaKey = "__inertia"

// withProps returns the payload with props, which must encode as a JSON
// object, under the key Inertia's client reads. An empty object leaves the
// payload as it was.
func withProps(name string, data jsontext.Value, props any) (jsontext.Value, error) {
	encoded, err := json.Marshal(props, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("broadcast: the Inertia props of %s don't encode as JSON: %w", name, err)
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(encoded, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("broadcast: the Inertia props of %s must be a JSON object, not %s", name, encoded)
	}
	if len(fields) == 0 {
		return data, nil
	}
	var payload map[string]jsontext.Value
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("broadcast: the payload of %s: %w", name, err)
	}
	if _, ok := payload[inertiaKey]; ok {
		return nil, fmt.Errorf("broadcast: the payload of %s has a %s field, which Inertia's live props use: rename it", name, inertiaKey)
	}

	envelope, err := json.Marshal(map[string]jsontext.Value{"props": encoded})
	if err != nil {
		return nil, err
	}
	combined := slices.Clone(data)
	if err := combined.Compact(); err != nil {
		return nil, err
	}
	combined = combined[:len(combined)-1]
	if len(payload) > 0 {
		combined = append(combined, ',')
	}
	combined = append(combined, `"`+inertiaKey+`":`...)
	combined = append(combined, envelope...)

	return append(combined, '}'), nil
}

// typeName is the name of event's type, without its package, as in
// OrderShipped.
func typeName(event any) string {
	t := reflect.TypeOf(event)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return t.Name()
}

func validateName(name string) error {
	if name == "" || len(name) > 200 || strings.HasPrefix(name, "pusher:") || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("broadcast: the event name %q needs 1 to 200 bytes, no control characters, and no pusher: prefix", name)
	}

	return nil
}

// A Member is who a presence channel's subscriber is: an ID, and the
// information that the channel's other subscribers see. Take both from the
// authenticated user, never from the request's input.
type Member struct {
	ID   string
	Info any
}

// A Grant lets one socket subscribe to a private or presence channel. It's
// the JSON body that answers the client's authorization request.
type Grant struct {
	Auth        string `json:"auth"`
	ChannelData string `json:"channel_data,omitzero"`
}

// Authorize returns the grant that lets socket subscribe to channel, which
// must be private or presence, signed with the connection's credentials. A
// presence channel's grant carries member, which must have an ID.
//
// Only a [Reverb] connection signs grants, so for another connection the
// error responds with a 403.
func (b *Broadcaster) Authorize(socket string, channel Channel, member *Member) (Grant, error) {
	if err := ValidateSocket(socket); err != nil {
		return Grant{}, err
	}
	conn, err := b.connection(b.connectionName())
	if err != nil {
		return Grant{}, err
	}
	reverb, ok := conn.(*Reverb)
	if !ok {
		return Grant{}, statusError{http.StatusForbidden, fmt.Sprintf("broadcast: the connection %q can't authorize subscriptions: only a Reverb connection can", b.connectionName())}
	}

	var channelData string
	if channel.kind == PresenceChannel {
		if member == nil || member.ID == "" {
			return Grant{}, errors.New("broadcast: a presence channel's member needs an ID")
		}
		data, err := json.Marshal(struct {
			UserID   string `json:"user_id"`
			UserInfo any    `json:"user_info"`
		}{member.ID, member.Info}, json.Deterministic(true))
		if err != nil {
			return Grant{}, fmt.Errorf("broadcast: the member's information doesn't encode as JSON: %w", err)
		}
		channelData = string(data)
	}

	return reverb.grant(socket, channel.String(), channelData)
}

// A statusError is an error that responds with its status.
type statusError struct {
	status  int
	message string
}

func (e statusError) Error() string   { return e.message }
func (e statusError) StatusCode() int { return e.status }
