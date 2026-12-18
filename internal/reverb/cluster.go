package reverb

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"go.laravel.com/redis"
)

// gatherTimeout is how long a node waits for the others to answer a query.
// A new presence subscriber waits this long for its member list when a node
// doesn't answer, so it's short: a node that takes longer is most likely
// gone.
const gatherTimeout = 5 * time.Second

// maxAttempts is how many times in a row a node tries to restore its
// subscription, once a second, before it gives up and stops, so that a
// supervisor can restart it.
const maxAttempts = 30

// silence is how long a node waits for a message before it pings Redis, and
// then how long it waits for the answer before it takes the connection for
// broken.
const silence = 15 * time.Second

// queueCapacity is how many messages from connections may wait to be
// published before the node drops new ones.
const queueCapacity = 1024

// A cluster is several servers, or nodes, that share a Redis pub/sub channel,
// so that behind a load balancer they act as one. Each node keeps its own
// connections and channels. Every message for subscribers goes through Redis,
// the sender's own node included, so that all nodes see a channel's messages
// in the one order Redis gives them. Reads of the whole cluster's state ask
// every node and gather their answers.
type cluster struct {
	server  *server
	client  redis.Client
	sub     *redis.PubSub
	channel string
	// node identifies this node, which receives the answers to its queries on
	// the channel named channel:node.
	node string
	log  Log

	queue chan outgoing
	// failed reports why the subscription was lost for good.
	failed chan error
	// closing is closed when the node stops, and life is cancelled once it
	// has.
	closing chan struct{}
	life    context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	pending map[string]*gather
	stopped bool
	// work holds the presence goroutines, and loops the subscriber and the
	// publisher.
	work  sync.WaitGroup
	loops sync.WaitGroup
}

// An outgoing message waits in the queue to be published on the Redis
// channel to.
type outgoing struct {
	to      string
	message []byte
}

// newCluster subscribes to channel, and to the node's own channel, and
// returns once Redis confirms it.
func newCluster(ctx context.Context, s *server, client redis.Client, channel string, log Log) (*cluster, error) {
	node := rand.Text()
	sub := client.Subscribe(ctx, channel, channel+":"+node)
	if _, err := sub.Receive(ctx); err != nil {
		_ = sub.Close()
		return nil, fmt.Errorf("failed to subscribe to the Redis channel `%s`: %w", channel, err)
	}

	life, cancel := context.WithCancel(context.Background())
	c := &cluster{
		server: s, client: client, sub: sub, channel: channel, node: node, log: log,
		queue: make(chan outgoing, queueCapacity), failed: make(chan error, 1), closing: make(chan struct{}),
		life: life, cancel: cancel, pending: map[string]*gather{},
	}
	c.loops.Go(c.receive)
	c.loops.Go(c.publishQueued)

	return c, nil
}

// close stops the node once its closed connections have told the cluster
// they left, or once deadline passes.
func (c *cluster) close(deadline context.Context) {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	waitFor(deadline, &c.work)
	close(c.closing)
	_ = c.sub.Close()
	waitFor(deadline, &c.loops)
	c.cancel()
	c.work.Wait()
	c.loops.Wait()
}

func waitFor(ctx context.Context, wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// start runs f on a goroutine of its own, unless the node is stopping.
func (c *cluster) start(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		c.work.Go(f)
	}
}

// receive handles the messages on the node's channels until it stops. When
// Redis can't be reached, it tries again once a second, and after
// maxAttempts failures in a row it gives up and reports why on failed.
func (c *cluster) receive() {
	attempts, pinged := 0, false
	for {
		received, err := c.next(pinged)
		if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() && !pinged {
			pinged, err = true, c.sub.Ping(c.life)
			if err == nil {
				continue
			}
		}
		if err == nil {
			attempts, pinged = 0, false
			if m, ok := received.(*redis.Message); ok {
				c.handle(m.Payload)
			}
			continue
		}

		pinged = false
		if attempts++; attempts == maxAttempts {
			c.failed <- fmt.Errorf("lost the subscription to the Redis channel `%s`: %w", c.channel, err)
			return
		}
		select {
		case <-c.closing:
			return
		case <-time.After(time.Second):
		}
	}
}

// next waits for the next message. Once the node has pinged a silent
// connection, it waits with a context deadline, which go-redis takes for a
// broken connection and redials, where ReceiveTimeout's is only silence.
func (c *cluster) next(pinged bool) (any, error) {
	if !pinged {
		return c.sub.ReceiveTimeout(c.life, silence)
	}
	ctx, cancel := context.WithTimeout(c.life, silence)
	defer cancel()

	return c.sub.Receive(ctx)
}

// handle handles one message from another node, or from this one. A message
// that can't be read is skipped.
func (c *cluster) handle(payload string) {
	var e envelope
	if err := json.Unmarshal([]byte(payload), &e); err != nil {
		c.fail("A message on the Redis channel `" + c.channel + "` couldn't be read, so it was skipped.")
		return
	}
	if e.Type == "reply" {
		c.mu.Lock()
		g := c.pending[e.Key]
		c.mu.Unlock()
		if g != nil {
			g.reply(e.Node, e.Answer)
		}
		return
	}

	a := c.server.byID(e.App)
	if a == nil {
		c.fail("A message on the Redis channel `" + c.channel + "` is for the unknown application `" + e.App + "`, so it was skipped.")
		return
	}
	if e.Type == "query" {
		c.post(c.channel+":"+e.Node, envelope{Type: "reply", Key: e.Key, Node: c.node, Answer: a.answer(e.Query)})
		return
	}
	e.deliver(a)
}

// publish publishes e to every node, waits for Redis to take it, and
// returns how many nodes it reached. When the connection drops before Redis
// answers, go-redis publishes it again, so an event may reach subscribers
// twice, as it may when the application's broadcast job retries.
func (c *cluster) publish(ctx context.Context, e envelope) (int64, error) {
	message, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}

	return c.client.Publish(ctx, c.channel, message).Result()
}

// post queues e to be published on the Redis channel to, for a goroutine
// that mustn't wait for Redis, such as a connection's reading goroutine.
// When the queue is full, it drops e.
func (c *cluster) post(to string, e envelope) {
	message, err := json.Marshal(e)
	if err != nil {
		c.fail("A message for the other servers couldn't be encoded, so it was dropped: " + err.Error())
		return
	}
	select {
	case c.queue <- outgoing{to, message}:
	default:
		c.fail("A message for the other servers was dropped, since too many are waiting to be published.")
	}
}

// publishQueued publishes the queued messages in order until the node stops,
// and then those still queued.
func (c *cluster) publishQueued() {
	publish := func(m outgoing) {
		if err := c.client.Publish(c.life, m.to, m.message).Err(); err != nil {
			c.fail("A message for the other servers was dropped: " + err.Error())
		}
	}
	for {
		select {
		case m := <-c.queue:
			publish(m)
		case <-c.closing:
			for len(c.queue) > 0 {
				publish(<-c.queue)
			}
			return
		}
	}
}

func (c *cluster) fail(reason string) {
	c.log.record(Activity{kind: failed, reason: reason})
}

// gather asks every node, this one included, the query q about the
// application a, and returns the answers that arrive within gatherTimeout or
// before ctx is done. It fails only when it can't publish the query.
func (c *cluster) gather(ctx context.Context, a *app, q query) ([]answer, error) {
	key, g := rand.Text(), newGather()
	c.mu.Lock()
	c.pending[key] = g
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
	}()

	// As many nodes answer as the query reached.
	reached, err := c.publish(ctx, envelope{Type: "query", App: a.settings.ID, Key: key, Node: c.node, Query: q})
	if err != nil {
		return nil, err
	}
	g.expect(int(reached))

	return g.wait(ctx), nil
}

// join tells a new presence subscriber who's on the channel across the
// cluster, then tells the other members about it, when this is the user's
// first connection here and their earliest anywhere.
//
// The member list comes after the subscription, and member events travel
// through Redis, so a subscriber may receive a channel's messages before
// its member list, and a member both in the list and as member_added. Other
// Reverb servers that scale through Redis have the same limit.
func (c *cluster) join(a *app, ch *channel, s *subscriber, added frame, first bool) {
	c.start(func() {
		answers, _ := c.gather(c.life, a, query{Names: []string{ch.name}, Members: true})
		state := merge(answers)[ch.name]

		ch.mu.Lock()
		if i, ok := ch.index[s.socket]; ok && ch.subscribers[i] == s {
			data := ch.subscriptionData()
			if state != nil {
				data = state.subscriptionData()
			}
			s.out.send(subscriptionSucceeded(ch.name, data))
			if replay := ch.replay(); replay != nil {
				s.out.send(replay)
			}
		}
		ch.mu.Unlock()

		me := memberState{ID: s.member.id, Socket: s.socket, At: s.subscribedAt}
		if first && (state == nil || me.ID == nil || earliest(state.Members, me)) {
			c.post(c.channel, envelope{Type: "relay", App: a.settings.ID, Channel: ch.name, Frame: added.payload(), Except: s.socket})
		}
	})
}

// leave tells the cluster that the user userID left the presence channel
// named channel, unless they're still subscribed on another node.
func (c *cluster) leave(a *app, channel string, userID jsontext.Value) {
	c.start(func() {
		answers, _ := c.gather(c.life, a, query{Names: []string{channel}, User: userKey(userID)})
		if state := merge(answers)[channel]; state == nil || len(state.Members) == 0 {
			c.post(c.channel, envelope{Type: "relay", App: a.settings.ID, Channel: channel, Frame: memberRemoved(channel, userID).payload()})
		}
	})
}

// An envelope is a message between nodes, which Type tells apart:
//
//   - event, an event the application published to Channels;
//   - relay, a frame for Channel's subscribers, such as a client event;
//   - terminate, which closes the connections of the user UserID;
//   - query, which asks each node about the application's channels;
//   - reply, a node's answer to the query Key.
type envelope struct {
	Type string `json:"type"`
	App  string `json:"app,omitzero"`

	// Event and Data are the event's name and data, the JSON strings the
	// application sent.
	Event    jsontext.Value `json:"event,omitzero"`
	Data     jsontext.Value `json:"data,omitzero"`
	Channels []string       `json:"channels,omitzero"`

	Channel string `json:"channel,omitzero"`
	// Frame is the message the relay delivers, and Remember whether cache
	// channels replay it.
	Frame    jsontext.Value `json:"frame,omitzero"`
	Remember bool           `json:"remember,omitzero"`
	// Except is the socket ID of the connection that doesn't receive the
	// event or frame, on whichever node holds it.
	Except string `json:"except,omitzero"`

	UserID string `json:"user_id,omitzero"`

	// Key identifies a query, and Node the node that sent the query or the
	// reply.
	Key    string `json:"key,omitzero"`
	Node   string `json:"node,omitzero"`
	Query  query  `json:"query,omitzero"`
	Answer answer `json:"answer,omitzero"`
}

// deliver hands an event, a relay, or a terminate to the application's
// connections on this node.
func (e *envelope) deliver(a *app) {
	switch e.Type {
	case "event":
		name, _ := stringValue(e.Event)
		a.publish(name, e.Event, e.Data, e.Channels, e.Except)
	case "relay":
		f := control(opText, e.Frame)
		a.with(e.Channel, func(ch *channel) {
			if e.Remember {
				ch.remember(f)
			}
			ch.broadcast(f, e.Except)
		})
	case "terminate":
		a.terminateUser(e.UserID)
	}
}

// A query asks each node about an application's channels.
type query struct {
	// Connections asks for how many connections are subscribed to a channel,
	// and nothing else.
	Connections bool `json:"connections,omitzero"`
	// Names lists the channels to describe, or when it's empty, Prefix
	// selects them by name.
	Names  []string `json:"names,omitzero"`
	Prefix string   `json:"prefix,omitzero"`
	// Members asks for each presence member's user_info, and User for the
	// member with that user key alone.
	Members bool   `json:"members,omitzero"`
	User    string `json:"user,omitzero"`
}

// An answer is what one node knows of the channels a query asks about.
type answer struct {
	Connections int64          `json:"connections,omitzero"`
	Channels    []channelState `json:"channels,omitzero"`
}

// A channelState is a channel with subscribers, as one node or the whole
// cluster sees it.
type channelState struct {
	Name          string `json:"name"`
	Subscriptions int    `json:"subscriptions"`
	// Anonymous reports whether a presence subscriber has no user ID.
	Anonymous bool           `json:"anonymous,omitzero"`
	Members   []memberState  `json:"members,omitzero"`
	Cache     jsontext.Value `json:"cache,omitzero"`
}

// A memberState is a presence member and their earliest connection.
type memberState struct {
	ID     jsontext.Value `json:"id"`
	Info   jsontext.Value `json:"info,omitzero"`
	Socket string         `json:"socket"`
	At     int64          `json:"at"`
}

// answer answers q with what this node knows.
func (a *app) answer(q query) answer {
	if q.Connections {
		return answer{Connections: a.subscribed.Load()}
	}
	var states []channelState
	add := func(ch *channel) {
		if !ch.empty() {
			states = append(states, ch.state(q))
		}
	}
	if len(q.Names) == 0 {
		a.forEach(func(ch *channel) {
			if strings.HasPrefix(ch.name, q.Prefix) {
				add(ch)
			}
		})
	}
	for _, name := range q.Names {
		a.with(name, add)
	}

	return answer{Channels: states}
}

func (c *channel) state(q query) channelState {
	s := channelState{Name: c.name, Subscriptions: len(c.subscribers), Anonymous: c.anonymous > 0}
	if c.cached != nil {
		s.Cache = c.cached.payload()
	}
	for key, m := range c.members {
		if q.User != "" && key != q.User {
			continue
		}
		first := m.sockets[0]
		member := memberState{ID: first.member.id, Socket: first.socket, At: first.subscribedAt}
		if q.Members {
			member.Info = first.member.info
		}
		s.Members = append(s.Members, member)
	}

	return s
}

// A census is what the nodes know of an application's channels, by name.
type census map[string]*channelState

// merge combines the nodes' answers. A channel's subscriptions add up, and
// a user on several nodes is one member, whose earliest connection the
// census keeps.
func merge(answers []answer) census {
	merged := census{}
	for _, a := range answers {
		for _, s := range a.Channels {
			m := merged[s.Name]
			if m == nil {
				m = &channelState{Name: s.Name}
				merged[s.Name] = m
			}
			m.Subscriptions += s.Subscriptions
			m.Anonymous = m.Anonymous || s.Anonymous
			m.Members = append(m.Members, s.Members...)
			if m.Cache == nil {
				m.Cache = s.Cache
			}
		}
	}
	for _, m := range merged {
		m.Members = distinct(m.Members)
	}

	return merged
}

// distinct keeps each user's earliest connection, in the order the users
// subscribed.
func distinct(members []memberState) []memberState {
	slices.SortFunc(members, earlier)
	seen := map[string]bool{}

	return slices.DeleteFunc(members, func(m memberState) bool {
		key := userKey(m.ID)
		duplicate := seen[key]
		seen[key] = true

		return duplicate
	})
}

// earlier orders connections by when they subscribed, then by socket ID, so
// that every node puts them in the same order.
func earlier(a, b memberState) int {
	return cmp.Or(cmp.Compare(a.At, b.At), strings.Compare(a.Socket, b.Socket))
}

// earliest reports whether me is its user's earliest connection among
// members, which distinct returned.
func earliest(members []memberState, me memberState) bool {
	key := userKey(me.ID)
	i := slices.IndexFunc(members, func(m memberState) bool { return userKey(m.ID) == key })

	return i < 0 || earlier(me, members[i]) <= 0
}

// total returns how many connections the nodes say are subscribed to a
// channel. Socket IDs are unique across nodes, so the sum counts each
// connection once.
func total(answers []answer) int64 {
	var n int64
	for _, a := range answers {
		n += a.Connections
	}

	return n
}

// info returns the details of each named channel, as app.info does.
func (c census) info(channels []string, want infoFields) [][]byte {
	details := make([][]byte, len(channels))
	for i, name := range channels {
		if s := c[name]; s != nil {
			details[i] = describe(want, kindOf(name), s.Subscriptions, len(s.Members), s.Cache)
		} else {
			details[i] = vacantInfo(want)
		}
	}

	return details
}

// channels returns the details of each channel, by name, as app.channels
// does.
func (c census) channels(want infoFields) []channelInfo {
	names := slices.Sorted(maps.Keys(c))
	details := c.info(names, want)
	channels := make([]channelInfo, len(names))
	for i, name := range names {
		channels[i] = channelInfo{name, details[i]}
	}

	return channels
}

// users returns the user IDs subscribed to a presence channel, as app.users
// does.
func (c census) users(name string) ([]jsontext.Value, usersError) {
	s := c[name]
	switch {
	case s == nil:
		return nil, usersNotFound
	case kindOf(name) != kindPresence:
		return nil, usersNotPresence
	}
	ids := make([]jsontext.Value, len(s.Members))
	for i, m := range s.Members {
		ids[i] = m.ID
	}

	return ids, 0
}

// subscriptionData returns a presence channel's members across the cluster,
// as channel.subscriptionData does.
func (s *channelState) subscriptionData() []byte {
	var members []memberState
	if !s.Anonymous {
		members = s.Members
	}

	return presenceData(len(members), func(i int) member {
		return member{id: members[i].ID, key: userKey(members[i].ID), info: members[i].Info}
	})
}

// A gather collects the answers to one query, one for each node, until as
// many have answered as the query reached.
type gather struct {
	mu       sync.Mutex
	answers  map[string]answer
	expected int
	done     chan struct{}
}

func newGather() *gather {
	return &gather{answers: map[string]answer{}, expected: -1, done: make(chan struct{})}
}

// reply records the answer of node. A node that answers twice, as a query
// that go-redis publishes twice makes it, counts once.
func (g *gather) reply(node string, a answer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[node] = a
	g.check()
}

// expect records how many nodes the query reached, which may be known only
// after some have answered.
func (g *gather) expect(nodes int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.expected = nodes
	g.check()
}

func (g *gather) check() {
	if g.expected < 0 || len(g.answers) < g.expected {
		return
	}
	select {
	case <-g.done:
	default:
		close(g.done)
	}
}

// wait returns the answers once every node has answered, gatherTimeout has
// passed, or ctx is done.
func (g *gather) wait(ctx context.Context) []answer {
	timer := time.NewTimer(gatherTimeout)
	defer timer.Stop()
	select {
	case <-g.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Collect(maps.Values(g.answers))
}
