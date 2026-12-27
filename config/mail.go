package config

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Mail holds the email configuration, including the default mailer, default
// sender, and credentials for each built-in mailer.
type Mail struct {
	// Mailer names the default mailer, read from MAIL_MAILER. Built-in mailers
	// are log, resend, ses, and failover, and applications may register
	// custom mailers in laravel.Options.Mailers.
	Mailer string
	// FromAddress is the default sender email address when a message does not
	// specify one, read from MAIL_FROM_ADDRESS.
	FromAddress string
	// FromName is the default sender display name when a message does not
	// specify one, read from MAIL_FROM_NAME. It defaults to APP_NAME.
	FromName string
	// LogoURL is the image URL displayed in the mail layout header, read from
	// MAIL_LOGO_URL. When empty, the layout displays APP_NAME instead.
	LogoURL string
	// Failover lists the mailer names that the failover mailer tries in order.
	// When empty, the failover mailer tries resend and then ses.
	Failover []string
	// Resend holds the settings for the resend mailer.
	Resend Resend
	// SES holds the settings for the ses mailer.
	SES SES
	// QueueConnection names the queue connection for queued emails, read from
	// MAIL_QUEUE_CONNECTION. When empty, Laravel uses the default queue
	// connection.
	QueueConnection string
	// Queue names the queue for queued emails, read from MAIL_QUEUE. When
	// empty, Laravel uses the queue connection's default queue.
	Queue string
	// Tries is how many times a worker may try to send a queued email, read
	// from MAIL_TRIES. It defaults to 3. Zero means 1 attempt.
	Tries int
	// Backoff is how long to wait before each retry of a queued email, read
	// from MAIL_BACKOFF as seconds separated by commas. It defaults to 10
	// seconds and then 1 minute. The final entry repeats for any later
	// retries, and an empty slice retries immediately.
	Backoff []time.Duration
}

// Resend holds the settings for sending email through Resend.
type Resend struct {
	// Key is the Resend API key, read from RESEND_API_KEY.
	Key string
}

// SES holds the settings for sending email through Amazon SES.
type SES struct {
	// Region is the AWS region for sending email. The mailer reads SES_REGION,
	// then AWS_DEFAULT_REGION. If both are empty, the mailer uses the standard
	// AWS chain (AWS_REGION, the AWS profile, or EC2 instance metadata) and
	// falls back to us-east-1.
	Region string
	// Credentials holds explicit AWS keys for signing requests. When empty, the
	// mailer resolves credentials using the standard AWS chain, such as an IAM
	// role.
	Credentials AWSCredentials
	// ConfigurationSet names the SES configuration set attached to every
	// outgoing email, read from SES_CONFIGURATION_SET.
	ConfigurationSet string
	// Endpoint overrides the regional SES endpoint, read from
	// AWS_ENDPOINT_URL_SESV2, such as for a local SES emulator.
	Endpoint string
}

func mailFromEnv(env *Env, appName string) Mail {
	return Mail{
		Mailer:      strings.ToLower(env.String("MAIL_MAILER", "log")),
		FromAddress: env.String("MAIL_FROM_ADDRESS", "hello@example.com"),
		FromName:    env.String("MAIL_FROM_NAME", appName),
		LogoURL:     env.String("MAIL_LOGO_URL", ""),
		Resend:      Resend{Key: env.String("RESEND_API_KEY", "")},
		SES: SES{
			Region:           env.String("SES_REGION", env.String("AWS_DEFAULT_REGION")),
			Credentials:      awsCredentialsFromEnv(env),
			ConfigurationSet: env.String("SES_CONFIGURATION_SET", ""),
			Endpoint:         env.String("AWS_ENDPOINT_URL_SESV2", ""),
		},
		QueueConnection: env.String("MAIL_QUEUE_CONNECTION", ""),
		Queue:           env.String("MAIL_QUEUE", ""),
		Tries:           env.Value("MAIL_TRIES", 3, parseTries),
		Backoff:         env.Value("MAIL_BACKOFF", []time.Duration{10 * time.Second, time.Minute}, parseBackoff),
	}
}

func parseTries(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, errors.New("isn't a whole number from 1 up")
	}

	return n, nil
}

// parseBackoff reads a list of seconds, such as 10,60,600.
func parseBackoff(value string) ([]time.Duration, error) {
	var backoff []time.Duration
	for delay := range strings.SplitSeq(value, ",") {
		seconds, err := parseCount(strings.TrimSpace(delay))
		if err != nil {
			return nil, errors.New("isn't a list of whole seconds separated by commas, such as 10,60,600")
		}
		backoff = append(backoff, time.Duration(seconds)*time.Second)
	}

	return backoff, nil
}
