package reverb

// Several servers acting as one through Redis: the messages between them,
// how their answers merge, and end to end on the server in
// LARAVEL_TEST_REDIS_URL.

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/config"
	"go.laravel.com/redis"
)

func TestEnvelopesKeepTheirShapeOnTheWire(t *testing.T) {
	for _, test := range []struct {
		envelope envelope
		wire     string
	}{
		{
			envelope{Type: "event", App: "app", Event: jsontext.Value(`"OrderShipped"`), Data: jsontext.Value(`"{\"id\":1}"`), Channels: []string{"orders"}, Except: "1.2"},
			`{"type":"event","app":"app","event":"OrderShipped","data":"{\"id\":1}","channels":["orders"],"except":"1.2"}`,
		},
		{
			envelope{Type: "relay", App: "app", Channel: "presence-chat", Frame: jsontext.Value(`{"event":"client-typing"}`), Except: "1.2", Remember: true},
			`{"type":"relay","app":"app","channel":"presence-chat","frame":{"event":"client-typing"},"remember":true,"except":"1.2"}`,
		},
		{
			envelope{Type: "terminate", App: "app", UserID: "7"},
			`{"type":"terminate","app":"app","user_id":"7"}`,
		},
		{
			envelope{Type: "query", App: "app", Key: "K", Node: "N", Query: query{Names: []string{"presence-chat"}, User: "7"}},
			`{"type":"query","app":"app","key":"K","node":"N","query":{"names":["presence-chat"],"user":"7"}}`,
		},
		{
			envelope{Type: "reply", Key: "K", Node: "N", Answer: answer{Channels: []channelState{{
				Name: "presence-chat", Subscriptions: 1, Members: []memberState{{ID: jsontext.Value("7"), Socket: "1.2", At: 5}},
			}}}},
			`{"type":"reply","key":"K","node":"N","answer":{"channels":[{"name":"presence-chat","subscriptions":1,"members":[{"id":7,"socket":"1.2","at":5}]}]}}`,
		},
	} {
		wire, err := json.Marshal(test.envelope)
		if err != nil {
			t.Fatal(err)
		}
		if string(wire) != test.wire {
			t.Errorf("a %s encodes as\n%s\nwant\n%s", test.envelope.Type, wire, test.wire)
		}
		var decoded envelope
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(test.envelope, decoded); diff != "" {
			t.Errorf("a %s round-trips with a difference (-want +got):\n%s", test.envelope.Type, diff)
		}
	}
}

func TestAnswersMergeIntoOneCensus(t *testing.T) {
	taylor := func(id, socket string, at int64) memberState {
		return memberState{ID: jsontext.Value(id), Info: jsontext.Value(`{"name":"Taylor"}`), Socket: socket, At: at}
	}
	jess := memberState{ID: jsontext.Value(`"2"`), Socket: "9.1", At: 2}
	cached := jsontext.Value(`{"event":"PriceChanged"}`)
	census := merge([]answer{
		{Channels: []channelState{
			{Name: "presence-team", Subscriptions: 2, Members: []memberState{taylor(`"1"`, "5.1", 3)}},
			{Name: "cache-prices", Subscriptions: 1},
		}},
		{Channels: []channelState{
			// The same user, with the number for an ID, joined earlier here.
			{Name: "presence-team", Subscriptions: 2, Members: []memberState{jess, taylor("1", "4.1", 1)}},
			{Name: "cache-prices", Subscriptions: 2, Cache: cached},
			{Name: "presence-anonymous", Subscriptions: 1, Anonymous: true, Members: []memberState{jess}},
		}},
	})

	want := infoFields{occupied: true, userCount: true, subscriptionCount: true, cache: true}
	details := census.info([]string{"presence-team", "cache-prices", "nobody"}, want)
	for i, want := range []string{
		`{"occupied":true,"user_count":2}`,
		`{"occupied":true,"subscription_count":3,"cache":{"event":"PriceChanged"}}`,
		`{"occupied":false}`,
	} {
		if string(details[i]) != want {
			t.Errorf("details[%d] = %s, want %s", i, details[i], want)
		}
	}

	ids, failure := census.users("presence-team")
	if failure != 0 || len(ids) != 2 || string(ids[0]) != "1" || string(ids[1]) != `"2"` {
		t.Errorf("users = %s, %d, want the earliest connection's ID for each user, in the order they joined", ids, failure)
	}
	if _, failure := census.users("nobody"); failure != usersNotFound {
		t.Errorf("a channel no node has answers %d, want usersNotFound", failure)
	}
	if _, failure := census.users("cache-prices"); failure != usersNotPresence {
		t.Errorf("a channel that isn't presence answers %d, want usersNotPresence", failure)
	}

	if data := census["presence-team"].subscriptionData(); string(data) != `{"presence":{"count":2,"ids":[1,"2"],"hash":{"1":{"name":"Taylor"},"2":{}}}}` {
		t.Errorf("the member list is %s", data)
	}
	if data := census["presence-anonymous"].subscriptionData(); string(data) != `{"presence":{"count":0,"ids":[],"hash":{}}}` {
		t.Errorf("a member list with an anonymous subscriber on any node is %s, want it empty", data)
	}

	list := census.channels(infoFields{})
	if len(list) != 3 || list[0].name != "cache-prices" || list[2].name != "presence-team" {
		t.Errorf("channels = %v, want every node's channels by name", list)
	}
	if n := total([]answer{{Connections: 2}, {Connections: 3}}); n != 5 {
		t.Errorf("total = %d, want 5", n)
	}
}

func TestOnlyAUsersEarliestConnectionAnnouncesThem(t *testing.T) {
	members := distinct([]memberState{
		{ID: jsontext.Value("1"), Socket: "8.1", At: 10},
		{ID: jsontext.Value(`"1"`), Socket: "3.1", At: 10},
		{ID: jsontext.Value("2"), Socket: "1.1", At: 1},
	})
	for _, test := range []struct {
		me   memberState
		want bool
	}{
		{memberState{ID: jsontext.Value("1"), Socket: "3.1", At: 10}, true},
		{memberState{ID: jsontext.Value("1"), Socket: "8.1", At: 10}, false},
		{memberState{ID: jsontext.Value(`"2"`), Socket: "4.1", At: 3}, false},
		{memberState{ID: jsontext.Value("3"), Socket: "4.1", At: 3}, true},
	} {
		if got := earliest(members, test.me); got != test.want {
			t.Errorf("earliest(%+v) = %v, want %v", test.me, got, test.want)
		}
	}
}

func TestGathersFinishOnceEveryNodeHasAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The count arrives last.
		g := newGather()
		g.reply("a", answer{Connections: 1})
		g.reply("b", answer{Connections: 2})
		g.expect(2)
		start := time.Now()
		if n := total(g.wait(t.Context())); n != 3 || time.Since(start) != 0 {
			t.Errorf("waited %v for %d connections, want 3 at once", time.Since(start), n)
		}

		// A node answering twice counts once, and the last reply finishes.
		g = newGather()
		g.expect(2)
		g.reply("a", answer{Connections: 1})
		g.reply("a", answer{Connections: 1})
		go func() {
			time.Sleep(time.Second)
			g.reply("b", answer{Connections: 2})
		}()
		start = time.Now()
		if n := total(g.wait(t.Context())); n != 3 || time.Since(start) != time.Second {
			t.Errorf("waited %v for %d connections, want 3 after a second", time.Since(start), n)
		}

		// A node that doesn't answer leaves what the others said.
		g = newGather()
		g.expect(2)
		g.reply("a", answer{Connections: 1})
		start = time.Now()
		if n := total(g.wait(t.Context())); n != 1 || time.Since(start) != gatherTimeout {
			t.Errorf("waited %v for %d connections, want 1 after gatherTimeout", time.Since(start), n)
		}

		// So does a request that ends first.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start = time.Now()
		if answers := newGather().wait(ctx); len(answers) != 0 || time.Since(start) != time.Second {
			t.Errorf("waited %v for %v, want nothing after a second", time.Since(start), answers)
		}
	})
}

func TestAGatherThatCantPublishForgetsItsQuery(t *testing.T) {
	c := &cluster{client: refusing(t), channel: "reverb", pending: map[string]*gather{}}
	if _, err := c.gather(t.Context(), newApp(config.NewReverbApp("app", "key", secret), Log{}), query{}); err == nil {
		t.Error("gather succeeded without Redis")
	}
	if len(c.pending) != 0 {
		t.Errorf("pending = %v, want the query forgotten", c.pending)
	}
}

// refusing returns a client whose every connection fails.
func refusing(t *testing.T) redis.Client {
	client := goredis.NewClient(&goredis.Options{
		MaxRetries: -1,
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("connection refused")
		},
	})
	t.Cleanup(func() { client.Close() })

	return client
}

func TestServeFailsWhenItCantSubscribe(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	settings := config.Reverb{Apps: []config.ReverbApp{config.NewReverbApp("app", "key", secret)}, Scaling: &config.ReverbScaling{Channel: "reverb"}}
	err = Serve(t.Context(), listener, settings, nil, refusing(t), Log{}, nil)
	if err == nil || err.Error() != "failed to subscribe to the Redis channel `reverb`: connection refused" {
		t.Errorf("Serve returned %v", err)
	}
}

func TestServeFailsWhenItCantRestoreItsSubscription(t *testing.T) {
	for _, silent := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			// Redis confirms the subscription, then hangs up, or goes silent
			// as a vanished peer does, and can't be reached again.
			client := goredis.NewClient(&goredis.Options{
				// An address that needs no lookup, which would leave the
				// bubble.
				Addr:            "127.0.0.1:6379",
				Protocol:        2,
				DisableIdentity: true,
				MaxRetries:      -1,
				Dialer:          onceRedis(silent),
			})
			defer client.Close()

			settings := config.Reverb{Apps: []config.ReverbApp{config.NewReverbApp("app", "key", secret)}, Scaling: &config.ReverbScaling{Channel: "reverb"}}
			start := time.Now()
			err := Serve(t.Context(), newIdleListener(), settings, nil, client, Log{}, nil)
			if err == nil || !strings.HasPrefix(err.Error(), "lost the subscription to the Redis channel `reverb`: ") {
				t.Errorf("Serve returned %v", err)
			}
			want := (maxAttempts - 1) * time.Second
			if silent {
				// The silence, then the unanswered ping.
				want += 2 * silence
			}
			if waited := time.Since(start); waited != want {
				t.Errorf("Serve gave up after %v, want %v", waited, want)
			}
		})
	}
}

// onceRedis returns a dialer that reaches a fake Redis once. It confirms a
// subscription to reverb, then hangs up, or when silent stops answering.
func onceRedis(silent bool) func(context.Context, string, string) (net.Conn, error) {
	var dials atomic.Int32

	return func(context.Context, string, string) (net.Conn, error) {
		if dials.Add(1) > 1 {
			return nil, errors.New("connection refused")
		}
		server, conn := net.Pipe()
		go func() {
			command := make([]byte, 1024)
			answered := false
			for {
				n, err := server.Read(command)
				switch {
				case err != nil:
					return
				case answered:
				case !bytes.Contains(command[:n], []byte("subscribe")):
					// An empty answer to HELLO.
					_, _ = server.Write([]byte("*0\r\n"))
				default:
					_, _ = server.Write([]byte("*3\r\n$9\r\nsubscribe\r\n$6\r\nreverb\r\n:1\r\n"))
					answered = true
					if !silent {
						server.Close()
					}
				}
			}
		}()

		return conn, nil
	}
}

// An idleListener accepts no connections until it's closed, without
// touching the network, so a server can run in a synctest bubble.
type idleListener struct {
	closed chan struct{}
	once   sync.Once
}

func newIdleListener() *idleListener { return &idleListener{closed: make(chan struct{})} }

func (l *idleListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *idleListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *idleListener) Addr() net.Addr { return &net.TCPAddr{} }

// testRedis returns a client for the server in LARAVEL_TEST_REDIS_URL, and
// skips the test when it isn't set.
func testRedis(t *testing.T) redis.Client {
	t.Helper()
	url := os.Getenv("LARAVEL_TEST_REDIS_URL")
	if url == "" {
		t.Skip("LARAVEL_TEST_REDIS_URL isn't set")
	}
	connections := redis.New(config.Redis{Connections: map[string]config.RedisConnection{"default": {URL: url}}})
	t.Cleanup(func() { connections.Close() })
	client, err := connections.Client("default")
	if err != nil {
		t.Fatal(err)
	}

	return client
}

// scaling returns the settings of an application that scales over a Redis
// channel of the test's own.
func scaling(t *testing.T) config.Reverb {
	return config.Reverb{
		MaxRequestSize: 10_000,
		Apps:           []config.ReverbApp{config.NewReverbApp("app", "key", secret)},
		Scaling:        &config.ReverbScaling{Channel: "reverbtest:" + t.Name()},
	}
}

// scaled serves the same application on two servers that share a Redis
// channel of their own, with client, and returns the channel and the
// servers.
func scaled(t *testing.T, client redis.Client, log Log) (string, *testServer, *testServer) {
	t.Helper()
	settings := scaling(t)
	servers := make([]*testServer, 2)
	for i := range servers {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		servers[i] = serveOn(t, listener, settings, nil, client, log)
	}

	return settings.Scaling.Channel, servers[0], servers[1]
}

func TestClusteredEventsReachEveryNodeExceptTheSender(t *testing.T) {
	_, a, b := scaled(t, testRedis(t), Log{})
	onA, onB, sender := a.browser(), b.browser(), b.browser()
	for _, browser := range []*browser{onA, onB, sender} {
		browser.subscribe("orders", nil)
	}

	status, body := a.publish(map[string]any{
		"name": "OrderShipped", "channel": "orders", "data": `{"id":1}`, "socket_id": sender.id, "info": "subscription_count",
	})
	if status != http.StatusOK {
		t.Fatalf("publishing answered %d: %v", status, body)
	}
	equalJSON(t, body, `{"channels":{"orders":{"subscription_count":3}}}`)
	for _, browser := range []*browser{onA, onB} {
		equalJSON(t, browser.receive(), `{"event":"OrderShipped","channel":"orders","data":{"id":1}}`)
	}
	sender.receivesNothing()

	_, body = b.request(http.MethodPost, "/apps/app/batch_events", map[string]any{"batch": []any{
		map[string]any{"name": "A", "channel": "orders", "data": "{}", "info": "subscription_count"},
		map[string]any{"name": "B", "channel": "nobody", "data": "{}"},
	}})
	equalJSON(t, body, `{"batch":[{"subscription_count":3},{}]}`)
	equalJSON(t, onA.receive()["event"], `"A"`)
}

func TestClusteredWhispersCarryTheSendersUserID(t *testing.T) {
	_, a, b := scaled(t, testRedis(t), Log{})
	taylor, jess := a.browser(), b.browser()
	taylor.subscribe("presence-chat", map[string]any{"user_id": 1})
	jess.subscribe("presence-chat", map[string]any{"user_id": 2})
	taylor.receive()

	taylor.send(map[string]any{"event": "client-typing", "channel": "presence-chat", "data": map[string]any{"typing": true}, "user_id": 2})
	equalJSON(t, jess.receive(), `{"event":"client-typing","channel":"presence-chat","data":{"typing":true},"user_id":1}`)
	taylor.receivesNothing()
}

func TestClusteredPresenceAnnouncesAUserOnce(t *testing.T) {
	_, a, b := scaled(t, testRedis(t), Log{})
	taylor := map[string]any{"user_id": 1, "user_info": map[string]any{"name": "Taylor"}}
	firstTab, jess, secondTab := a.browser(), b.browser(), b.browser()

	firstTab.subscribe("presence-team", taylor)
	here := jess.subscribe("presence-team", map[string]any{"user_id": "2"})
	equalJSON(t, here["data"], `{"presence":{"count":2,"ids":[1,"2"],"hash":{"1":{"name":"Taylor"},"2":{}}}}`)
	equalJSON(t, firstTab.receive(), `{"event":"pusher_internal:member_added","channel":"presence-team","data":{"user_id":"2"}}`)

	// Taylor's second tab, on the other node, isn't announced.
	here = secondTab.subscribe("presence-team", taylor)
	equalJSON(t, here["data"].(map[string]any)["presence"].(map[string]any)["count"], `2`)
	jess.receivesNothing()
	firstTab.receivesNothing()

	// Nor is her first tab leaving, while the second stays.
	firstTab.conn.Close()
	jess.receivesNothing()
	secondTab.send(map[string]any{"event": "pusher:unsubscribe", "data": map[string]any{"channel": "presence-team"}})
	equalJSON(t, jess.receive(), `{"event":"pusher_internal:member_removed","channel":"presence-team","data":{"user_id":1}}`)
	jess.receivesNothing()
}

func TestClusteredAPIReadsMergeEveryNode(t *testing.T) {
	_, a, b := scaled(t, testRedis(t), Log{})
	taylor := map[string]any{"user_id": 1}
	a.browser().subscribe("presence-team", taylor)
	b.browser().subscribe("presence-team", taylor)
	b.browser().subscribe("orders", nil)
	a.browser()

	_, body := a.request(http.MethodGet, "/apps/app/connections", nil)
	equalJSON(t, body, `{"connections":3}`)
	_, body = a.request(http.MethodGet, "/apps/app/channels?info=user_count,subscription_count", nil)
	equalJSON(t, body, `{"channels":{"orders":{"subscription_count":1},"presence-team":{"user_count":1}}}`)
	_, body = a.request(http.MethodGet, "/apps/app/channels?filter_by_prefix=presence-", nil)
	equalJSON(t, body, `{"channels":{"presence-team":{}}}`)
	_, body = a.request(http.MethodGet, "/apps/app/channels/orders?info=subscription_count", nil)
	equalJSON(t, body, `{"occupied":true,"subscription_count":1}`)
	_, body = a.request(http.MethodGet, "/apps/app/channels/presence-team/users", nil)
	equalJSON(t, body, `{"users":[{"id":1}]}`)

	if status, _ := a.request(http.MethodGet, "/apps/app/channels/orders/users", nil); status != http.StatusBadRequest {
		t.Errorf("the users of a channel on another node that isn't presence answered %d, want 400", status)
	}
	if status, _ := a.request(http.MethodGet, "/apps/app/channels/nobody/users", nil); status != http.StatusNotFound {
		t.Errorf("the users of a channel no node has answered %d, want 404", status)
	}
}

func TestClusteredTerminationClosesTheUsersConnectionsOnEveryNode(t *testing.T) {
	_, a, b := scaled(t, testRedis(t), Log{})
	taylor := b.browser()
	taylor.subscribe("presence-team", map[string]any{"user_id": 1})

	if status, _ := a.request(http.MethodPost, "/apps/app/users/1/terminate_connections", nil); status != http.StatusOK {
		t.Fatalf("terminating answered %d", status)
	}
	taylor.closes()
}

func TestClusteredRequestsAnswer503WhenRedisCantBeReached(t *testing.T) {
	testRedis(t)
	options, err := goredis.ParseURL(os.Getenv("LARAVEL_TEST_REDIS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	// The subscription connects, and nothing after it does.
	var dials atomic.Int32
	options.MaxRetries = -1
	options.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) > 1 {
			return nil, errors.New("connection refused")
		}
		var d net.Dialer

		return d.DialContext(ctx, network, addr)
	}
	client := goredis.NewClient(options)
	t.Cleanup(func() { client.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := serveOn(t, listener, scaling(t), nil, client, Log{})

	if status, body := a.publish(map[string]any{"name": "A", "channel": "orders", "data": "{}"}); status != http.StatusServiceUnavailable {
		t.Errorf("publishing answered %d %v, want 503", status, body)
	}
	if status, _ := a.request(http.MethodGet, "/apps/app/connections", nil); status != http.StatusServiceUnavailable {
		t.Errorf("connections answered %d, want 503", status)
	}
}

func TestClusteredNodesSkipMessagesTheyCantRead(t *testing.T) {
	client := testRedis(t)
	log, activities := NewLog()
	channel, a, b := scaled(t, client, log)
	listeners := []*browser{a.browser(), b.browser()}
	for _, listener := range listeners {
		listener.subscribe("orders", nil)
	}

	for _, message := range []string{"not json", `{"type":"event","app":"elsewhere"}`} {
		if err := client.Publish(t.Context(), channel, message).Err(); err != nil {
			t.Fatal(err)
		}
	}
	a.publish(map[string]any{"name": "A", "channel": "orders", "data": "{}"})
	for _, listener := range listeners {
		equalJSON(t, listener.receive()["event"], `"A"`)
	}

	var failures []string
	for len(activities) > 0 {
		if activity := <-activities; activity.Failed() {
			failures = append(failures, activity.String())
		}
	}
	want := []string{
		"A message on the Redis channel `" + channel + "` couldn't be read, so it was skipped.",
		"A message on the Redis channel `" + channel + "` is for the unknown application `elsewhere`, so it was skipped.",
	}
	// Both servers skip both messages.
	if diff := cmp.Diff(append(want, want...), failures, cmpopts.SortSlices(strings.Compare)); diff != "" {
		t.Errorf("failures mismatch (-want +got):\n%s", diff)
	}
}
