package config

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

// Broadcasting holds the settings for publishing events to browsers over
// WebSockets.
type Broadcasting struct {
	// Connection names the default broadcast connection in
	// [Broadcasting.Connections], read from BROADCAST_CONNECTION. Built-in
	// connections are reverb, log, and discard. When unset, Laravel discards
	// broadcasts.
	Connection string
	// Connections maps broadcast connection names to their settings. [FromEnv]
	// defines reverb (from REVERB_* variables), log, and discard. Add an entry
	// to publish through another server:
	//
	//	cfg.Broadcasting.Connections["pusher"] = config.BroadcastConnection{
	//		Driver: "reverb",
	//		AppID:  env.String("PUSHER_APP_ID", ""),
	//		Key:    env.String("PUSHER_APP_KEY", ""),
	//		Secret: env.String("PUSHER_APP_SECRET", ""),
	//		URL:    "https://api-mt1.pusher.com",
	//	}
	Connections map[string]BroadcastConnection
	// QueueConnection names the queue connection for queued broadcasts, read
	// from BROADCAST_QUEUE_CONNECTION. When empty, Laravel uses the default
	// queue connection.
	QueueConnection string
	// Queue names the queue for queued broadcasts, read from BROADCAST_QUEUE.
	// When empty, Laravel uses the queue connection's default queue.
	Queue string
}

// BroadcastConnection holds the settings for a single broadcast connection.
type BroadcastConnection struct {
	// Driver selects how the connection publishes events: reverb sends to a
	// server speaking the Pusher HTTP API, log writes to the application log,
	// and discard drops broadcasts.
	Driver string
	// AppID is the Reverb application ID, read from REVERB_APP_ID.
	AppID string
	// Key is the Reverb application key, read from REVERB_APP_KEY.
	Key string
	// Secret is the Reverb application secret, read from REVERB_APP_SECRET.
	// Keep this value on the server.
	Secret string
	// URL is the Reverb server URL, such as http://localhost:8080, built from
	// REVERB_SCHEME, REVERB_HOST, and REVERB_PORT.
	URL string
	// Timeout limits how long each HTTP request to the broadcast server may
	// take. Zero defaults to ten seconds.
	Timeout time.Duration
}

func broadcastingFromEnv(env *Env) Broadcasting {
	host := env.String("REVERB_HOST", "localhost")
	port := Value(env, "REVERB_PORT", 8080, parsePort)
	scheme := Value(env, "REVERB_SCHEME", "http", parseScheme)

	return Broadcasting{
		Connection: strings.ToLower(env.String("BROADCAST_CONNECTION", "discard")),
		Connections: map[string]BroadcastConnection{
			"reverb": {
				Driver: "reverb",
				AppID:  env.String("REVERB_APP_ID", ""),
				Key:    env.String("REVERB_APP_KEY", ""),
				Secret: env.String("REVERB_APP_SECRET", ""),
				URL:    scheme + "://" + net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port)),
			},
			"log":     {Driver: "log"},
			"discard": {Driver: "discard"},
		},
		QueueConnection: env.String("BROADCAST_QUEUE_CONNECTION", ""),
		Queue:           env.String("BROADCAST_QUEUE", ""),
	}
}

func parseScheme(value string) (string, error) {
	switch scheme := strings.ToLower(value); scheme {
	case "http", "https":
		return scheme, nil
	}

	return "", errors.New("isn't http or https")
}
