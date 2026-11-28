package reverb

import (
	"encoding/json/jsontext"
	"strconv"
	"time"
)

// The messages the server sends over a connection, in the Pusher protocol's
// format. An event's data is itself JSON, encoded as a string inside the
// message, which is how Pusher clients such as pusher-js read it.

var (
	pingFrame  = textFrame(`{"event":"pusher:ping"}`)
	pongFrame  = textFrame(`{"event":"pusher:pong"}`)
	closeFrame = closing(0)
)

func textFrame(payload string) frame {
	return finish(append(newPayload(len(payload)), payload...), opText)
}

// quote appends s to b as a JSON string.
func quote[S ~string | ~[]byte](b []byte, s S) []byte {
	b, _ = jsontext.AppendQuote(b, s)

	return b
}

// A jsonObject writes a JSON object's members onto a buffer.
type jsonObject struct {
	b       []byte
	members int
}

func newObject(b []byte) *jsonObject { return &jsonObject{b: append(b, '{')} }

// key starts the member name, whose value the caller appends to o.b.
func (o *jsonObject) key(name string) {
	if o.members > 0 {
		o.b = append(o.b, ',')
	}
	o.members++
	o.b = append(quote(o.b, name), ':')
}

func (o *jsonObject) end() []byte { return append(o.b, '}') }

func connectionEstablished(socket string, activityTimeout time.Duration) frame {
	data := `{"socket_id":"` + socket + `","activity_timeout":` + strconv.Itoa(int(activityTimeout/time.Second)) + `}`
	b := append(newPayload(64+len(data)), `{"event":"pusher:connection_established","data":`...)

	return finish(append(quote(b, data), '}'), opText)
}

// subscriptionSucceeded answers a subscription, with the channel's data
// already encoded as JSON.
func subscriptionSucceeded(channel string, data []byte) frame {
	b := append(newPayload(80+len(data)+len(channel)), `{"event":"pusher_internal:subscription_succeeded","data":`...)
	b = append(quote(b, data), `,"channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

// subscriptionError answers a subscription that the server refuses without
// closing the connection, such as one over the connection's channel limit.
func subscriptionError(channel, kind, message string) frame {
	data := `{"type":"` + kind + `","error":"` + message + `","status":4300}`
	b := append(newPayload(64+len(data)+len(channel)), `{"event":"pusher:subscription_error","data":`...)
	b = append(quote(b, data), `,"channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

// cacheMiss answers a subscription to a cache channel that has no event to
// replay yet.
func cacheMiss(channel string) frame {
	b := append(newPayload(48+len(channel)), `{"event":"pusher:cache_miss","channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

// memberAdded tells a presence channel's members about a new member, whose
// channel_data the subscription carried.
func memberAdded(channel, channelData string) frame {
	b := append(newPayload(64+len(channelData)+len(channel)), `{"event":"pusher_internal:member_added","data":`...)
	b = append(quote(b, channelData), `,"channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

func memberRemoved(channel string, userID jsontext.Value) frame {
	data := append(append([]byte(`{"user_id":`), userID...), '}')
	b := append(newPayload(64+len(data)+len(channel)), `{"event":"pusher_internal:member_removed","data":`...)
	b = append(quote(b, data), `,"channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

// encodeEvent encodes an event the application published, whose name and
// data are JSON strings as the application sent them.
func encodeEvent(name, data jsontext.Value, channel string) frame {
	b := append(newPayload(32+len(name)+len(data)+len(channel)), `{"event":`...)
	b = append(append(append(append(b, name...), `,"data":`...), data...), `,"channel":`...)

	return finish(append(quote(b, channel), '}'), opText)
}

// clientEvent encodes a client event, which carries its data as JSON rather
// than as an encoded string, with the sender's presence user ID when it has
// one.
func clientEvent(name, channel string, data, userID jsontext.Value) frame {
	o := newObject(newPayload(48 + len(name) + len(channel) + len(data) + len(userID)))
	o.key("event")
	o.b = quote(o.b, name)
	o.key("channel")
	o.b = quote(o.b, channel)
	o.key("data")
	if data == nil {
		data = jsontext.Value("null")
	}
	o.b = append(o.b, data...)
	if userID != nil {
		o.key("user_id")
		o.b = append(o.b, userID...)
	}

	return finish(o.end(), opText)
}

// A pusherError is an error the server reports to a connection with a
// pusher:error message. Codes from 4000 to 4099 tell Pusher clients not to
// reconnect, and codes from 4200 to 4299 tell them to reconnect right away.
// The zero value is no error.
type pusherError uint8

const (
	// errUnknownApplication: the connection named an application key the
	// server doesn't serve.
	errUnknownApplication pusherError = iota + 1
	// errOverConnectionQuota: the application already holds its maximum
	// number of connections.
	errOverConnectionQuota
	// errUnauthorized: the subscription's auth signature doesn't match the
	// channel.
	errUnauthorized
	// errOriginNotAllowed: the connection's Origin isn't one of the
	// application's allowed origins.
	errOriginNotAllowed
	// errNotAMember: the connection sent a client event to a channel it
	// isn't subscribed to.
	errNotAMember
	// errInvalidMessage: the message isn't JSON, or lacks the fields its
	// event needs.
	errInvalidMessage
	// errPongNotReceived: the connection didn't answer the server's ping.
	errPongNotReceived
	// errClientEventsDisabled: the application doesn't accept client
	// events.
	errClientEventsDisabled
	// errRateLimited: the connection sent more messages than its rate limit
	// allows.
	errRateLimited
)

func (e pusherError) code() int {
	switch e {
	case errUnknownApplication:
		return 4001
	case errOverConnectionQuota:
		return 4004
	case errUnauthorized, errOriginNotAllowed, errNotAMember:
		return 4009
	case errInvalidMessage:
		return 4200
	case errPongNotReceived:
		return 4201
	}

	return 4301
}

func (e pusherError) message() string {
	switch e {
	case errUnknownApplication:
		return "Application does not exist"
	case errOverConnectionQuota:
		return "Application is over connection quota"
	case errUnauthorized:
		return "Connection is unauthorized"
	case errOriginNotAllowed:
		return "Origin not allowed"
	case errNotAMember:
		return "The client is not a member of the specified channel."
	case errInvalidMessage:
		return "Invalid message format"
	case errPongNotReceived:
		return "Pong reply not received in time"
	case errClientEventsDisabled:
		return "The app does not have client messaging enabled."
	}

	return "Rate limit exceeded"
}

// errorFrames holds each error's pusher:error message, by error.
var errorFrames = func() []frame {
	frames := make([]frame, errRateLimited+1)
	for e := errUnknownApplication; e <= errRateLimited; e++ {
		data := `{"code":` + strconv.Itoa(e.code()) + `,"message":"` + e.message() + `"}`
		b := append(newPayload(32+len(data)), `{"event":"pusher:error","data":`...)
		frames[e] = finish(append(quote(b, data), '}'), opText)
	}

	return frames
}()

func (e pusherError) frame() frame { return errorFrames[e] }
