package config

import (
	"cmp"
	"strings"
	"time"
)

// SMS holds text message settings, including the default sender, default
// origin number, and Telnyx sender credentials.
type SMS struct {
	// Sender names the default SMS sender, read from SMS_SENDER. Built-in
	// senders are log and telnyx, and applications may add named Telnyx
	// senders in [SMS.Senders] or senders of their own with
	// laravel.Registrar.SMSSender. It defaults to log, which records messages
	// without sending them.
	Sender string
	// From is the default phone number, short code, or sender ID used when
	// neither the sender nor the message specifies one, read from SMS_FROM.
	From string
	// QueueConnection names the queue connection for queued SMS messages, read
	// from SMS_QUEUE_CONNECTION. When empty, Laravel uses the default queue
	// connection.
	QueueConnection string
	// Queue names the queue for queued SMS messages, read from SMS_QUEUE. When
	// empty, Laravel uses the queue connection's default queue.
	Queue string
	// Telnyx holds the settings for the default telnyx sender.
	Telnyx Telnyx
	// Senders maps additional named Telnyx senders, such as a separate account
	// for on-call alerts. [FromEnv] leaves this map empty so your application
	// can populate it:
	//
	//	cfg.SMS.Senders = map[string]config.Telnyx{
	//		"alerts": {Key: env.String("TELNYX_ALERTS_KEY", ""), From: "+15555550150"},
	//	}
	Senders map[string]Telnyx
}

// Telnyx holds the settings for a sender that delivers SMS messages through
// Telnyx's messaging API. Telnyx requires [Telnyx.From],
// [Telnyx.MessagingProfileID], or both.
type Telnyx struct {
	// Key is the Telnyx API key, read from TELNYX_KEY, or from TELNYX_API_KEY
	// when TELNYX_KEY is unset.
	Key string
	// MessagingProfileID identifies the Telnyx messaging profile used to send
	// messages, read from TELNYX_MESSAGING_PROFILE_ID. When set without a
	// From number, Telnyx selects a number from the profile's number pool.
	MessagingProfileID string
	// From is the phone number, short code, or sender ID for this sender,
	// overriding [SMS.From]. A number set on an individual message still takes
	// precedence.
	From string
	// Endpoint overrides Telnyx's API base URL. When empty, Laravel uses
	// https://api.telnyx.com.
	Endpoint string
	// Timeout limits how long a single HTTP request to Telnyx may take. Zero
	// defaults to 10 seconds.
	Timeout time.Duration
}

func smsFromEnv(env *Env) SMS {
	return SMS{
		Sender:          strings.ToLower(env.String("SMS_SENDER", "log")),
		From:            env.String("SMS_FROM", ""),
		QueueConnection: env.String("SMS_QUEUE_CONNECTION", ""),
		Queue:           env.String("SMS_QUEUE", ""),
		Telnyx: Telnyx{
			Key:                cmp.Or(env.String("TELNYX_KEY", ""), env.String("TELNYX_API_KEY", "")),
			MessagingProfileID: env.String("TELNYX_MESSAGING_PROFILE_ID", ""),
		},
	}
}
