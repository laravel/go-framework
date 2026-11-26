package config

import "strings"

// Mail holds the email configuration, including the default mailer, default
// sender, and credentials for each built-in mailer.
type Mail struct {
	// Mailer names the default mailer, read from MAIL_MAILER. Built-in mailers
	// are log, resend, ses, smtp, and failover, and applications may register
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
	// SMTP holds the settings for the smtp mailer.
	SMTP SMTP
	// QueueConnection names the queue connection for queued emails, read from
	// MAIL_QUEUE_CONNECTION. When empty, Laravel uses the default queue
	// connection.
	QueueConnection string
	// Queue names the queue for queued emails, read from MAIL_QUEUE. When
	// empty, Laravel uses the queue connection's default queue.
	Queue string
}

// Resend holds the settings for sending email through Resend.
type Resend struct {
	// Key is the Resend API key, read from RESEND_KEY.
	Key string
}

// SES holds the settings for sending email through Amazon SES.
type SES struct {
	// Region is the AWS region, read from AWS_DEFAULT_REGION. When empty, the
	// mailer resolves the region using the standard AWS chain (AWS_REGION, the
	// AWS profile, or EC2 instance metadata) and falls back to us-east-1.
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

// SMTP holds the settings for sending email through an SMTP server.
type SMTP struct {
	// Scheme selects the transport security mode, read from MAIL_SCHEME: smtp
	// upgrades to TLS when the server advertises STARTTLS, and smtps connects
	// over TLS immediately. When empty, Laravel uses smtps on port 465 and smtp
	// on all other ports.
	Scheme string
	// Host is the SMTP server hostname or IP address, read from MAIL_HOST.
	Host string
	// Port is the SMTP server port, read from MAIL_PORT.
	Port int
	// Username is the SMTP authentication username, read from MAIL_USERNAME.
	// When empty, the mailer connects without authentication.
	Username string
	// Password is the SMTP authentication password, read from MAIL_PASSWORD.
	Password string
	// LocalDomain is the domain name sent in the SMTP EHLO greeting, read from
	// MAIL_EHLO_DOMAIN. When empty, it defaults to localhost.
	LocalDomain string
}

func mailFromEnv(env *Env, appName string) Mail {
	return Mail{
		Mailer:      strings.ToLower(env.String("MAIL_MAILER", "log")),
		FromAddress: env.String("MAIL_FROM_ADDRESS", "hello@example.com"),
		FromName:    env.String("MAIL_FROM_NAME", appName),
		LogoURL:     env.String("MAIL_LOGO_URL", ""),
		Resend:      Resend{Key: env.String("RESEND_KEY", "")},
		SES: SES{
			Region: env.String("AWS_DEFAULT_REGION", ""),
			Credentials: AWSCredentials{
				AccessKeyID:     env.String("AWS_ACCESS_KEY_ID", ""),
				SecretAccessKey: env.String("AWS_SECRET_ACCESS_KEY", ""),
				SessionToken:    env.String("AWS_SESSION_TOKEN", ""),
			},
			ConfigurationSet: env.String("SES_CONFIGURATION_SET", ""),
			Endpoint:         env.String("AWS_ENDPOINT_URL_SESV2", ""),
		},
		SMTP: SMTP{
			Scheme:      strings.ToLower(env.String("MAIL_SCHEME", "")),
			Host:        env.String("MAIL_HOST", "127.0.0.1"),
			Port:        Value(env, "MAIL_PORT", 2525, parsePort),
			Username:    env.String("MAIL_USERNAME", ""),
			Password:    env.String("MAIL_PASSWORD", ""),
			LocalDomain: env.String("MAIL_EHLO_DOMAIN", ""),
		},
		QueueConnection: env.String("MAIL_QUEUE_CONNECTION", ""),
		Queue:           env.String("MAIL_QUEUE", ""),
	}
}
