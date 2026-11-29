package resend_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mail/resend"
)

// appContext returns the context of a test application, whose HTTP client
// the transport sends with.
func appContext(t *testing.T) context.Context {
	t.Helper()

	return laraveltest.New(t, laravel.Options{Config: laraveltest.Config()}).Context()
}

func render(t *testing.T, message mail.Message) *mail.Email {
	t.Helper()
	mailer, err := mail.New(mail.Options{Config: config.Default(), Transports: map[string]mail.Transport{"log": mail.LogTransport{}}})
	if err != nil {
		t.Fatal(err)
	}
	email, err := mailer.To(mail.Address{Name: "Taylor", Email: "taylor@laravel.com"}).Render(context.Background(), message)
	if err != nil {
		t.Fatal(err)
	}

	return email
}

type received struct {
	header http.Header
	path   string
	body   map[string]any
}

func server(t *testing.T, status int, answer string) (*httptest.Server, *received) {
	t.Helper()
	got := &received{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.header, got.path = r.Header, r.URL.Path
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &got.body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)

	return srv, got
}

func TestSendPostsTheEmailToResend(t *testing.T) {
	srv, got := server(t, http.StatusOK, `{"id":"re_1"}`)
	email := render(t, mail.Message{
		Subject:     "Welcome",
		Text:        "Hi",
		BCC:         []mail.Address{{Email: "audit@acme.test"}},
		Tags:        map[string]string{"category": "welcome"},
		Headers:     map[string]string{"X-Campaign": "fall"},
		Attachments: []mail.Attachment{mail.AttachData([]byte("PDF"), "a.pdf"), mail.AttachURL("https://acme.test/b.pdf")},
		Options:     []mail.TransportOption{resend.Topic{ID: "product-updates"}},
	})

	if err := (&resend.Transport{Key: "re_123", Endpoint: srv.URL}).Send(appContext(t), email); err != nil {
		t.Fatal(err)
	}

	if got.path != "/emails" || got.header.Get("Authorization") != "Bearer re_123" || got.header.Get("Idempotency-Key") != email.ID {
		t.Errorf("path %s, headers %v", got.path, got.header)
	}
	want := map[string]any{
		"from":     `"Laravel" <hello@example.com>`,
		"to":       []any{`"Taylor" <taylor@laravel.com>`},
		"bcc":      []any{"audit@acme.test"},
		"subject":  "Welcome",
		"text":     "Hi",
		"headers":  map[string]any{"X-Campaign": "fall"},
		"tags":     []any{map[string]any{"name": "category", "value": "welcome"}},
		"topic_id": "product-updates",
		"attachments": []any{
			map[string]any{"filename": "a.pdf", "content_type": "application/pdf", "content": "UERG"},
			map[string]any{"filename": "b.pdf", "content_type": "application/pdf", "path": "https://acme.test/b.pdf"},
		},
	}
	if diff := cmp.Diff(want, got.body); diff != "" {
		t.Errorf("payload (-want +got):\n%s", diff)
	}
}

func TestATemplateSuppliesTheBody(t *testing.T) {
	srv, got := server(t, http.StatusOK, `{"id":"re_1"}`)
	template := resend.Template{ID: "welcome", Variables: map[string]any{"CTA_LINK": "https://acme.test/start"}}

	if err := (&resend.Transport{Key: "re_123", Endpoint: srv.URL}).Send(appContext(t), render(t, mail.Message{Options: []mail.TransportOption{template}})); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"id": "welcome", "variables": map[string]any{"CTA_LINK": "https://acme.test/start"}}, got.body["template"]); diff != "" {
		t.Errorf("template (-want +got):\n%s", diff)
	}

	err := (&resend.Transport{Key: "re_123", Endpoint: srv.URL}).Send(appContext(t), render(t, mail.Message{Text: "Hi", Options: []mail.TransportOption{template}}))
	if err == nil || !strings.Contains(err.Error(), "can't set View or Text") {
		t.Errorf("a template with a body sent: %v", err)
	}
}

func TestAResendRejectionShowsItsMessage(t *testing.T) {
	srv, _ := server(t, http.StatusUnprocessableEntity, `{"statusCode":422,"message":"Invalid to field."}`)

	err := (&resend.Transport{Key: "re_123", Endpoint: srv.URL}).Send(appContext(t), render(t, mail.Message{Text: "Hi"}))
	if err == nil || !strings.Contains(err.Error(), "HTTP 422: Invalid to field.") {
		t.Errorf("got %v", err)
	}
	if rejected, ok := errors.AsType[*mail.RejectedError](err); !ok || rejected.Status != 422 || !rejected.Permanent() {
		t.Errorf("got %#v, want a permanent *mail.RejectedError with status 422", err)
	}
	if err := (&resend.Transport{Endpoint: srv.URL}).Send(appContext(t), render(t, mail.Message{Text: "Hi"})); err == nil || !strings.Contains(err.Error(), "set RESEND_API_KEY") {
		t.Errorf("without a key: %v", err)
	}
}
