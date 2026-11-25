// Package smtp sends email through an SMTP server, such as Mailpit while
// you develop, or a provider's SMTP relay.
package smtp

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"time"

	"go.laravel.com/mail"
)

// Transport sends email through an SMTP server.
type Transport struct {
	// Scheme is smtp, which upgrades the connection to TLS when the server
	// offers STARTTLS, or smtps, which connects over TLS. Empty means smtps
	// on port 465 and smtp otherwise.
	Scheme string
	// Host and Port are the server's address.
	Host string
	Port int
	// Username and Password sign in to the server with PLAIN
	// authentication. Empty means the server needs no sign-in.
	Username string
	Password string
	// LocalDomain is the name the transport greets the server with. Empty
	// means localhost.
	LocalDomain string
	// TLS configures TLS connections. Nil verifies the server's
	// certificate for Host.
	TLS *tls.Config
}

// Send delivers the email in one SMTP session. The context's deadline, or
// else one minute, bounds the whole session.
func (t *Transport) Send(ctx context.Context, email *mail.Email) error {
	message, err := email.MIME(ctx)
	if err != nil {
		return err
	}

	client, err := t.dial(ctx)
	if err != nil {
		return fmt.Errorf("smtp: couldn't connect to %s: %w", t.address(), err)
	}
	defer client.Close()

	if err := client.Hello(cmp.Or(t.LocalDomain, "localhost")); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	if ok, _ := client.Extension("STARTTLS"); ok && t.scheme() == "smtp" {
		if err := client.StartTLS(t.tlsConfig()); err != nil {
			return fmt.Errorf("smtp: couldn't start TLS: %w", err)
		}
	}
	if t.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", t.Username, t.Password, t.Host)); err != nil {
			return fmt.Errorf("smtp: couldn't sign in: %w", err)
		}
	}

	if err := client.Mail(email.From.Email); err != nil {
		return rejected(fmt.Errorf("smtp: the server refused the sender: %w", err))
	}
	for _, recipient := range slices.Concat(email.To, email.CC, email.BCC) {
		if err := client.Rcpt(recipient.Email); err != nil {
			return rejected(fmt.Errorf("smtp: the server refused the recipient %s: %w", recipient.Email, err))
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	if _, err := w.Write(message); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	if err := w.Close(); err != nil {
		return rejected(fmt.Errorf("smtp: the server didn't accept the email: %w", err))
	}

	return client.Quit()
}

func (t *Transport) dial(ctx context.Context) (*smtp.Client, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}

	var conn net.Conn
	var err error
	if t.scheme() == "smtps" {
		conn, err = (&tls.Dialer{Config: t.tlsConfig()}).DialContext(ctx, "tcp", t.address())
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", t.address())
	}
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, t.Host)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	return client, nil
}

func (t *Transport) scheme() string {
	switch {
	case t.Scheme != "":
		return t.Scheme
	case t.Port == 465:
		return "smtps"
	}

	return "smtp"
}

func (t *Transport) address() string {
	return net.JoinHostPort(t.Host, strconv.Itoa(cmp.Or(t.Port, 25)))
}

func (t *Transport) tlsConfig() *tls.Config {
	if t.TLS != nil {
		return t.TLS
	}

	return &tls.Config{ServerName: t.Host}
}

// A RejectedError is the server's refusal of the email's sender, one of
// its recipients, or the message itself, with the SMTP reply code it
// answered, such as 550 for a mailbox that doesn't exist.
type RejectedError struct {
	Code int
	Err  error
}

func (e *RejectedError) Error() string {
	return e.Err.Error()
}

func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether sending again can't succeed: a 5xx reply.
// A queued email then fails without another try, and a 4xx reply, such
// as a full mailbox or greylisting, tries again.
func (e *RejectedError) Permanent() bool {
	return e.Code >= 500 && e.Code < 600
}

// rejected wraps err in a [RejectedError] when the server answered with
// an SMTP reply code, and returns it unchanged when the connection failed.
func rejected(err error) error {
	if reply, ok := errors.AsType[*textproto.Error](err); ok {
		return &RejectedError{Code: reply.Code, Err: err}
	}

	return err
}
