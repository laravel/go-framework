package smtp_test

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/config"
	"go.laravel.com/mail"
	"go.laravel.com/mail/smtp"
)

// session is what an SMTP server received in one session.
type session struct {
	commands []string
	data     string
}

// listen serves one SMTP session, replying with rejection to the command
// that starts with rejected.
func listen(t *testing.T, rejected, rejection string) (port int, done <-chan session) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	result := make(chan session, 1)

	go func() {
		var s session
		defer func() { result <- s }()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		text := textproto.NewConn(conn)
		reply := func(lines string) { _ = text.PrintfLine("%s", lines) }

		reply("220 test ESMTP")
		for {
			line, err := text.ReadLine()
			if err != nil {
				return
			}
			s.commands = append(s.commands, line)
			if rejected != "" && strings.HasPrefix(line, rejected) {
				reply(rejection)
				continue
			}
			switch verb, _, _ := strings.Cut(line, " "); strings.ToUpper(verb) {
			case "EHLO":
				reply("250-test\r\n250 AUTH PLAIN")
			case "AUTH":
				reply("235 2.7.0 Authenticated")
			case "DATA":
				reply("354 Go ahead")
				data, _ := bufio.NewReader(text.DotReader()).Peek(1 << 20)
				s.data = string(data)
				reply("250 2.0.0 Queued")
			case "QUIT":
				reply("221 Bye")
				return
			default:
				reply("250 OK")
			}
		}
	}()

	return ln.Addr().(*net.TCPAddr).Port, result
}

func render(t *testing.T) *mail.Email {
	t.Helper()
	mailer, err := mail.New(mail.Options{Config: config.Default(), Transports: map[string]mail.Transport{"log": mail.LogTransport{}}})
	if err != nil {
		t.Fatal(err)
	}
	email, err := mailer.To(mail.Address{Email: "taylor@laravel.com"}).BCC(mail.Address{Email: "audit@acme.test"}).
		Render(context.Background(), mail.Message{Subject: "Receipt", Text: "Thanks"})
	if err != nil {
		t.Fatal(err)
	}

	return email
}

func TestSendDeliversToEveryRecipient(t *testing.T) {
	port, done := listen(t, "", "")
	transport := &smtp.Transport{Host: "127.0.0.1", Port: port, Username: "app", Password: "secret", LocalDomain: "acme.test"}

	if err := transport.Send(context.Background(), render(t)); err != nil {
		t.Fatal(err)
	}

	s := <-done
	want := []string{"EHLO acme.test", "AUTH PLAIN AGFwcABzZWNyZXQ=", "MAIL FROM:<hello@example.com>", "RCPT TO:<taylor@laravel.com>", "RCPT TO:<audit@acme.test>", "DATA", "QUIT"}
	if diff := cmp.Diff(want, s.commands); diff != "" {
		t.Errorf("commands (-want +got):\n%s", diff)
	}
	if !strings.Contains(s.data, "Subject: Receipt\n") || !strings.HasSuffix(strings.TrimSpace(s.data), "Thanks") || strings.Contains(s.data, "audit@acme.test") {
		t.Errorf("data:\n%s", s.data)
	}
}

func TestAnAcceptedEmailIsNotRetriedWhenQuitFails(t *testing.T) {
	port, done := listen(t, "QUIT", "421 Service closing")
	err := (&smtp.Transport{Host: "127.0.0.1", Port: port}).Send(t.Context(), render(t))
	if err != nil {
		t.Fatal(err)
	}
	if s := <-done; !strings.Contains(s.data, "Subject: Receipt\n") {
		t.Fatalf("relay did not receive the email: %q", s.data)
	}
}

func TestARefusedRecipientFailsTheSend(t *testing.T) {
	port, _ := listen(t, "RCPT TO:<audit@acme.test>", "550 5.1.1 No such user")

	err := (&smtp.Transport{Host: "127.0.0.1", Port: port}).Send(context.Background(), render(t))
	if err == nil || !strings.Contains(err.Error(), "refused the recipient audit@acme.test: 550") {
		t.Errorf("got %v", err)
	}
}

func TestOnlyA5xxRejectionIsPermanent(t *testing.T) {
	for _, tt := range []struct {
		command, rejection string
		code               int
		permanent          bool
	}{
		{"MAIL FROM", "553 5.7.1 Sender address rejected", 553, true},
		{"DATA", "554 5.7.1 Message refused", 554, true},
		{"RCPT TO:<audit@acme.test>", "550 5.1.1 No such user", 550, true},
		{"RCPT TO:<audit@acme.test>", "452 4.2.2 Mailbox full", 452, false},
		{"RCPT TO:<taylor@laravel.com>", "451 4.7.1 Greylisted, try again later", 451, false},
	} {
		port, _ := listen(t, tt.command, tt.rejection)

		err := (&smtp.Transport{Host: "127.0.0.1", Port: port}).Send(context.Background(), render(t))
		rejected, ok := errors.AsType[*smtp.RejectedError](err)
		if !ok || rejected.Code != tt.code || rejected.Permanent() != tt.permanent {
			t.Errorf("%s answered %q: got %#v, want a RejectedError with code %d that's permanent: %t", tt.command, tt.rejection, err, tt.code, tt.permanent)
		}
	}
}

func TestAServerThatIsntListeningFailsTheSend(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	err := (&smtp.Transport{Host: "127.0.0.1", Port: port}).Send(context.Background(), render(t))
	if err == nil || !strings.Contains(err.Error(), "couldn't connect to 127.0.0.1:"+strconv.Itoa(port)) {
		t.Errorf("got %v", err)
	}
}
