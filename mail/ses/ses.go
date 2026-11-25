// Package ses sends email through Amazon SES's v2 API, signing each
// request with AWS Signature Version 4.
package ses

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/internal/aws"
	"go.laravel.com/mail"
)

// Transport sends email through Amazon SES.
type Transport struct {
	configurationSet string
	endpoint         string
	region           func() string
	credentials      aws.Provider
}

// New returns a transport that sends with cfg. It signs with cfg's keys
// when it has them, and otherwise with the credentials that the AWS SDKs
// would find, such as a server's IAM role.
func New(cfg config.SES) *Transport {
	return &Transport{
		configurationSet: cfg.ConfigurationSet,
		endpoint:         strings.TrimRight(cfg.Endpoint, "/"),
		region:           aws.Region(cfg.Region, cfg.Endpoint),
		credentials:      aws.CredentialsFor(cfg.Credentials),
	}
}

var client = &http.Client{Timeout: 30 * time.Second}

type destination struct {
	ToAddresses  []string `json:",omitempty"`
	CcAddresses  []string `json:",omitempty"`
	BccAddresses []string `json:",omitempty"`
}

type tag struct {
	Name  string
	Value string
}

type request struct {
	FromEmailAddress string
	Destination      destination
	Content          struct {
		Raw struct {
			Data []byte
		}
	}
	EmailTags            []tag  `json:",omitempty"`
	ConfigurationSetName string `json:",omitempty"`
}

// Send sends the email as a raw MIME message.
func (t *Transport) Send(ctx context.Context, email *mail.Email) error {
	if email.HTML == "" && email.Text == "" {
		return errors.New("ses: SES needs an HTML or text body")
	}
	raw, err := email.MIME(ctx)
	if err != nil {
		return err
	}

	body := request{
		FromEmailAddress: email.From.Email,
		Destination: destination{
			ToAddresses:  emails(email.To),
			CcAddresses:  emails(email.CC),
			BccAddresses: emails(email.BCC),
		},
		ConfigurationSetName: t.configurationSet,
	}
	body.Content.Raw.Data = raw
	for _, name := range slices.Sorted(maps.Keys(email.Tags)) {
		body.EmailTags = append(body.EmailTags, tag{Name: name, Value: email.Tags[name]})
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	region := t.region()
	endpoint := cmp.Or(t.endpoint, "https://email."+region+".amazonaws.com")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v2/email/outbound-emails", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := (aws.Signer{Credentials: t.credentials, Region: region, Service: "ses"}).Sign(ctx, req, aws.PayloadHash(data)); err != nil {
		return fmt.Errorf("ses: couldn't sign the request: %w", err)
	}

	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("ses: couldn't send the email: %w", err)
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

		return &mail.RejectedError{Status: res.StatusCode, Err: fmt.Errorf("ses: SES rejected the email with HTTP %d: %s", res.StatusCode, message)}
	}

	return nil
}

func emails(addresses []mail.Address) []string {
	list := make([]string, len(addresses))
	for i, address := range addresses {
		list[i] = address.Email
	}

	return list
}
