// Package smtp provides a [mail.Transport] that delivers email through an SMTP
// server, such as Mailpit in local development or a production SMTP relay.
//
// Configure [Transport] with your server address and optional credentials, then
// pass it to [mail.New]:
//
//	transport := &smtp.Transport{Host: "127.0.0.1", Port: 1025}
//	err := transport.Send(ctx, email)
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

// Transport implements [mail.Transport] by sending raw MIME messages over
// SMTP or SMTPS.
type Transport struct {
	// Scheme selects "smtp" (upgrading with STARTTLS when advertised) or
	// "smtps" (implicit TLS). Empty defaults to "smtps" on port 465 and "smtp"
	// otherwise.
	Scheme string
	// Host is the SMTP server hostname or IP address.
	Host string
	// Port is the SMTP server port. Zero defaults to 25.
	Port int
	// Username authenticates with PLAIN auth when non-empty.
	Username string
	// Password is the password used with Username for PLAIN authentication.
	Password string
	// LocalDomain is the hostname sent in the EHLO/HELO greeting. Empty
	// defaults to "localhost".
	LocalDomain string
	// TLS customizes TLS handshakes. Nil verifies the server certificate
	// against Host.
	TLS *tls.Config
}

// Send encodes email as MIME and delivers it in a single SMTP session bounded
// by ctx's deadline (or 1 minute if ctx has no deadline). Server refusals
// return a [*RejectedError].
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
		return rejected(fmt.Errorf("smtp: %w", err))
	}
	if _, err := w.Write(message); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	if err := w.Close(); err != nil {
		return rejected(fmt.Errorf("smtp: the server didn't accept the email: %w", err))
	}

	// The relay accepted DATA. Retrying after a failed QUIT would send it again.
	_ = client.Quit()
	return nil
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

// RejectedError reports that the SMTP server rejected the sender, a recipient,
// or the message data with an SMTP reply code such as 550.
type RejectedError struct {
	// Code is the numeric SMTP reply code returned by the server.
	Code int
	// Err describes the SMTP refusal.
	Err error
}

// Error returns the rejection message.
func (e *RejectedError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying rejection error.
func (e *RejectedError) Unwrap() error {
	return e.Err
}

// Permanent reports whether retrying cannot succeed, which is true for 5xx
// SMTP replies. Queued email jobs stop retrying on 5xx responses and retry on
// transient 4xx replies.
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
