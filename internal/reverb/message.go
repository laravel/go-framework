package reverb

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
)

// The messages a connection sends to the server, parsed once as they arrive.

type messageKind uint8

const (
	// msgIgnored is an event that isn't a pusher: or client- event, which the
	// server ignores.
	msgIgnored messageKind = iota
	// msgPing is pusher:ping, which the server answers with pusher:pong.
	msgPing
	// msgPong is pusher:pong, the answer to the server's ping.
	msgPong
	// msgEstablished is pusher:connection_established, which the server
	// answers by repeating the handshake.
	msgEstablished
	msgSubscribe
	msgUnsubscribe
	// msgClientEvent is a client- event for the other subscribers of a
	// channel.
	msgClientEvent
)

// A message is one message from a connection.
type message struct {
	kind    messageKind
	channel string

	// auth is a subscription's signature, as key:signature.
	auth string
	// channelData is a subscription's channel_data, the JSON its signature
	// covers, and hasChannelData whether it has any.
	channelData    string
	hasChannelData bool
	// member is who channelData says subscribes.
	member member

	// event names a client event.
	event string
	// data is a client event's data, decoded when it was sent as a JSON
	// string. It's nil when the event has none, or null.
	data jsontext.Value
}

// lenient reads JSON with repeated member names, keeping the last, as other
// Reverb servers do.
var lenient = jsontext.AllowDuplicateNames(true)

// parse parses text, decoding a data field that holds JSON as a string.
func parse(text []byte) (message, pusherError) {
	var envelope struct {
		Event   jsontext.Value `json:"event"`
		Channel jsontext.Value `json:"channel"`
		Data    jsontext.Value `json:"data"`
	}
	if !isObject(text) || json.Unmarshal(text, &envelope, lenient) != nil {
		return message{}, errInvalidMessage
	}
	event, ok := stringValue(envelope.Event)
	if !ok {
		return message{}, errInvalidMessage
	}
	data := decoded(envelope.Data)
	if name, ok := strings.CutPrefix(event, "pusher:"); ok {
		return parsePusher(name, data)
	}

	channel, ok := stringValue(envelope.Channel)
	if !ok || data != nil && data[0] != '{' && data[0] != '[' {
		return message{}, errInvalidMessage
	}
	if !strings.HasPrefix(event, "client-") {
		return message{kind: msgIgnored}, 0
	}

	return message{kind: msgClientEvent, event: event, channel: channel, data: data}, 0
}

func parsePusher(event string, data jsontext.Value) (message, pusherError) {
	if data != nil && data[0] != '{' {
		return message{}, errInvalidMessage
	}

	switch event {
	case "ping":
		return message{kind: msgPing}, 0
	case "pong":
		return message{kind: msgPong}, 0
	case "connection_established":
		return message{kind: msgEstablished}, 0
	case "subscribe", "unsubscribe":
	default:
		return message{}, errInvalidMessage
	}

	var fields struct {
		Channel     jsontext.Value `json:"channel"`
		Auth        jsontext.Value `json:"auth"`
		ChannelData jsontext.Value `json:"channel_data"`
	}
	if data != nil && json.Unmarshal(data, &fields, lenient) != nil {
		return message{}, errInvalidMessage
	}
	channel, ok := stringValue(fields.Channel)
	if !ok {
		return message{}, errInvalidMessage
	}
	if event == "unsubscribe" {
		return message{kind: msgUnsubscribe, channel: channel}, 0
	}

	m := message{kind: msgSubscribe, channel: channel}
	auth, _, authOK := optionalString(fields.Auth)
	channelData, hasData, dataOK := optionalString(fields.ChannelData)
	if !authOK || !dataOK {
		return message{}, errInvalidMessage
	}
	m.auth = auth
	if hasData {
		if m.member, ok = parseMember(channelData); !ok {
			return message{}, errInvalidMessage
		}
		m.channelData, m.hasChannelData = channelData, true
	}

	return m, 0
}

// parseMember reads the user_id and user_info of a subscription's
// channel_data, which must be a JSON object.
func parseMember(channelData string) (member, bool) {
	var fields struct {
		UserID   jsontext.Value `json:"user_id"`
		UserInfo jsontext.Value `json:"user_info"`
	}
	data := []byte(channelData)
	if !isObject(data) || json.Unmarshal(data, &fields, lenient) != nil {
		return member{}, false
	}

	var m member
	if len(fields.UserID) > 0 && fields.UserID[0] != 'n' {
		m.id, m.key = fields.UserID, userKey(fields.UserID)
	}
	if len(fields.UserInfo) > 0 && fields.UserInfo[0] != 'n' {
		m.info = fields.UserInfo
	}

	return m, true
}

// userKey compares user IDs by their text, so the number 1 and the string
// "1" name the same user.
func userKey(id jsontext.Value) string {
	if key, ok := stringValue(id); ok {
		return key
	}

	return string(id)
}

// isObject reports whether text starts a JSON object.
func isObject(text []byte) bool {
	text = bytes.TrimLeft(text, " \t\r\n")

	return len(text) > 0 && text[0] == '{'
}

// stringValue returns the string that v, a JSON value, holds. It's false
// when v is missing or isn't a string.
func stringValue(v jsontext.Value) (string, bool) {
	if len(v) < 2 || v[0] != '"' {
		return "", false
	}
	if bytes.IndexByte(v, '\\') < 0 {
		return string(v[1 : len(v)-1]), true
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "", false
	}

	return s, true
}

// optionalString returns the string that v holds and whether it holds one.
// A missing or null v holds none; any other value that isn't a string isn't
// ok.
func optionalString(v jsontext.Value) (s string, present, ok bool) {
	if len(v) == 0 || v[0] == 'n' {
		return "", false, true
	}
	s, ok = stringValue(v)

	return s, ok, ok
}

// decoded returns the JSON that the string v holds, when it holds JSON, or
// else v. It returns nil for a missing or null value.
func decoded(v jsontext.Value) jsontext.Value {
	if len(v) == 0 || v[0] == 'n' {
		return nil
	}
	if v[0] == '"' {
		s, _ := stringValue(v)
		if inner := jsontext.Value(strings.TrimSpace(s)); inner.IsValid(lenient) {
			if inner[0] == 'n' {
				return nil
			}

			return inner
		}
	}

	return v
}
