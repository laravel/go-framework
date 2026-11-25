// Package resend sends email through Resend's API, and holds the options
// that only Resend reads: hosted templates and topics.
//
//	mail.Message{
//		Subject: "Welcome to Acme",
//		Options: []mail.TransportOption{resend.Template{ID: "welcome", Variables: map[string]any{"CTA_LINK": link}}},
//	}
package resend

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.laravel.com/mail"
)

// A Template sends an email with a template that Resend hosts, which
// supplies the body, so the message has no View or Text. Variables fill in
// the template's placeholders.
type Template struct {
	ID        string         `json:"id"`
	Variables map[string]any `json:"variables,omitempty"`
}

// TransportOption names the option, so a Template is a mail.TransportOption.
func (Template) TransportOption() string { return "resend.template" }

// A Topic lets the recipient unsubscribe from one kind of email, such as
// product updates, by the topic's ID in Resend.
type Topic struct {
	ID string `json:"id"`
}

// TransportOption names the option, so a Topic is a mail.TransportOption.
func (Topic) TransportOption() string { return "resend.topic" }

// Transport sends email through Resend.
type Transport struct {
	// Key is the API key, from RESEND_KEY.
	Key string
	// Endpoint is Resend's API. Empty means https://api.resend.com.
	Endpoint string
	// Client sends the requests. Nil means a client with a 30 second
	// timeout.
	Client *http.Client
}

var defaultClient = &http.Client{Timeout: 30 * time.Second}

// Send sends the email. The email's ID is the request's idempotency key.
func (t *Transport) Send(ctx context.Context, email *mail.Email) error {
	if t.Key == "" {
		return errors.New("resend: the mailer has no API key: set RESEND_KEY")
	}
	payload, err := body(ctx, email)
	if err != nil {
		return err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := strings.TrimRight(cmp.Or(t.Endpoint, "https://api.resend.com"), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/emails", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", email.ID)

	client := cmp.Or(t.Client, defaultClient)
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("resend: couldn't send the email: %w", err)
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var rejection struct {
			Message string `json:"message"`
		}
		message := strings.TrimSpace(string(answer))
		if json.Unmarshal(answer, &rejection) == nil && rejection.Message != "" {
			message = rejection.Message
		}

		return &mail.RejectedError{Status: res.StatusCode, Err: fmt.Errorf("resend: Resend rejected the email with HTTP %d: %s", res.StatusCode, message)}
	}

	return nil
}

type tag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Content     string `json:"content,omitempty"`
	Path        string `json:"path,omitempty"`
	ContentID   string `json:"content_id,omitempty"`
}

type payload struct {
	From        string            `json:"from"`
	To          []string          `json:"to"`
	CC          []string          `json:"cc,omitempty"`
	BCC         []string          `json:"bcc,omitempty"`
	ReplyTo     []string          `json:"reply_to,omitempty"`
	Subject     string            `json:"subject,omitempty"`
	HTML        string            `json:"html,omitempty"`
	Text        string            `json:"text,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Tags        []tag             `json:"tags,omitempty"`
	Attachments []attachment      `json:"attachments,omitempty"`
	Template    *Template         `json:"template,omitempty"`
	TopicID     string            `json:"topic_id,omitempty"`
}

func body(ctx context.Context, email *mail.Email) (*payload, error) {
	p := &payload{
		From:    email.From.String(),
		To:      addresses(email.To),
		CC:      addresses(email.CC),
		BCC:     addresses(email.BCC),
		ReplyTo: addresses(email.ReplyTo),
		Subject: email.Subject,
		HTML:    email.HTML,
		Text:    email.Text,
		Headers: email.Headers,
	}
	for _, name := range slices.Sorted(maps.Keys(email.Tags)) {
		p.Tags = append(p.Tags, tag{Name: name, Value: email.Tags[name]})
	}

	remaining := int64(mail.AttachmentLimit)
	for _, file := range email.Attachments {
		entry := attachment{Filename: file.Name(), ContentType: file.ContentType(), ContentID: file.ContentID(), Path: file.URL()}
		if entry.Path == "" {
			data, err := file.Read(ctx)
			if err != nil {
				return nil, err
			}
			if remaining -= int64(len(data)); remaining < 0 {
				return nil, fmt.Errorf("resend: the attachment %s takes the email's attachments over %d MiB", file.Name(), mail.AttachmentLimit>>20)
			}
			entry.Content = base64.StdEncoding.EncodeToString(data)
		}
		p.Attachments = append(p.Attachments, entry)
	}

	template, ok, err := email.Option[Template]()
	if err != nil {
		return nil, err
	}
	if ok {
		if email.HTML != "" || email.Text != "" {
			return nil, errors.New("resend: a Resend template supplies the email's body, so the message can't set View or Text")
		}
		p.Template = &template
	}
	topic, _, err := email.Option[Topic]()
	if err != nil {
		return nil, err
	}
	p.TopicID = topic.ID

	return p, nil
}

func addresses(list []mail.Address) []string {
	formatted := make([]string, len(list))
	for i, address := range list {
		formatted[i] = address.String()
	}

	return formatted
}
