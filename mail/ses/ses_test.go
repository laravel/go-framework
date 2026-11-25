package ses_test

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

	"go.laravel.com/config"
	"go.laravel.com/mail"
	"go.laravel.com/mail/ses"
)

func render(t *testing.T, message mail.Message) *mail.Email {
	t.Helper()
	mailer, err := mail.New(mail.Options{Config: config.Default(), Transports: map[string]mail.Transport{"log": mail.LogTransport{}}})
	if err != nil {
		t.Fatal(err)
	}
	email, err := mailer.To(mail.Address{Email: "taylor@laravel.com"}).Render(context.Background(), message)
	if err != nil {
		t.Fatal(err)
	}

	return email
}

func TestSendPostsARawMessageToSES(t *testing.T) {
	var path, authorization string
	var body struct {
		FromEmailAddress     string
		Destination          map[string][]string
		Content              struct{ Raw struct{ Data []byte } }
		EmailTags            []map[string]string
		ConfigurationSetName string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &body); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"MessageId":"ses-1"}`)
	}))
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "ENVKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret")
	transport := ses.New(config.SES{Region: "eu-west-1", Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"}, ConfigurationSet: "transactional", Endpoint: srv.URL})

	err := transport.Send(context.Background(), render(t, mail.Message{
		Subject: "Receipt",
		Text:    "Thanks",
		BCC:     []mail.Address{{Email: "audit@acme.test"}},
		Tags:    map[string]string{"category": "receipts"},
	}))
	if err != nil {
		t.Fatal(err)
	}

	if path != "/v2/email/outbound-emails" || !strings.HasPrefix(authorization, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(authorization, "/eu-west-1/ses/aws4_request") {
		t.Errorf("path %s, authorization %s", path, authorization)
	}
	if diff := cmp.Diff(map[string][]string{"ToAddresses": {"taylor@laravel.com"}, "BccAddresses": {"audit@acme.test"}}, body.Destination); diff != "" {
		t.Errorf("destination (-want +got):\n%s", diff)
	}
	if body.FromEmailAddress != "hello@example.com" || body.ConfigurationSetName != "transactional" || body.EmailTags[0]["Name"] != "category" {
		t.Errorf("body %+v", body)
	}
	if raw := string(body.Content.Raw.Data); !strings.Contains(raw, "Subject: Receipt\r\n") || strings.Contains(raw, "audit@acme.test") {
		t.Errorf("raw message:\n%s", raw)
	}
}

func TestASESRejectionShowsItsMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"Email address is not verified."}`)
	}))
	defer srv.Close()

	err := ses.New(config.SES{Region: "us-east-1", Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"}, Endpoint: srv.URL}).Send(context.Background(), render(t, mail.Message{Text: "Hi"}))
	if err == nil || !strings.Contains(err.Error(), "HTTP 400: Email address is not verified.") {
		t.Errorf("got %v", err)
	}
	if rejected, ok := errors.AsType[*mail.RejectedError](err); !ok || rejected.Status != 400 {
		t.Errorf("got %#v, want a *mail.RejectedError with status 400", err)
	}
}

func TestATransportWithoutKeysSignsWithTheDefaultChain(t *testing.T) {
	var authorization, token string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization, token = r.Header.Get("Authorization"), r.Header.Get("X-Amz-Security-Token")
		_, _ = io.WriteString(w, `{"MessageId":"ses-1"}`)
	}))
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAROLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "role-secret")
	t.Setenv("AWS_SESSION_TOKEN", "role-token")

	err := ses.New(config.SES{Region: "us-east-1", Endpoint: srv.URL}).Send(context.Background(), render(t, mail.Message{Text: "Hi"}))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(authorization, "AWS4-HMAC-SHA256 Credential=ASIAROLE/") || token != "role-token" {
		t.Errorf("authorization %s, token %s", authorization, token)
	}
}

// A transport without a region signs for the one the AWS SDKs find, such as
// AWS_REGION.
func TestSendFindsTheRegion(t *testing.T) {
	var authorization string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"MessageId":"ses-1"}`)
	}))
	defer srv.Close()
	t.Setenv("AWS_REGION", "ap-south-1")

	err := ses.New(config.SES{Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"}, Endpoint: srv.URL}).Send(context.Background(), render(t, mail.Message{Text: "Hi"}))
	if err != nil || !strings.Contains(authorization, "/ap-south-1/ses/aws4_request") {
		t.Errorf("Send = %v, signed with %q", err, authorization)
	}
}
