package slack_test

import (
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/slack"
)

func distributed(t *testing.T) *laraveltest.Client {
	cfg := laraveltest.Config()
	cfg.Slack.ClientID = "123.456"
	cfg.Slack.ClientSecret = "client-secret"

	return laraveltest.New(t, laravel.Options{Config: cfg})
}

func TestTheAuthorizeURLAsksForTheBotScopesWithTheState(t *testing.T) {
	client := distributed(t)

	got, err := url.Parse(slack.AuthorizeURL(client.Context(), "s&t=1", "chat:write", "incoming-webhook"))
	if err != nil {
		t.Fatal(err)
	}

	want := url.Values{"client_id": {"123.456"}, "scope": {"chat:write,incoming-webhook"}, "state": {"s&t=1"}}
	if got.Host != "slack.com" || got.Path != "/oauth/v2/authorize" || !cmp.Equal(got.Query(), want) {
		t.Errorf("got %s, want Slack's consent screen with %v", got, want)
	}
}

func TestInstallTradesTheCodeForTheWorkspacesBotToken(t *testing.T) {
	client := distributed(t)
	api := httpclienttest.New(client).Respond("slack.com/api/oauth.v2.access", httpclienttest.JSON(map[string]any{
		"ok":           true,
		"access_token": "xoxb-installed",
		"scope":        "chat:write,incoming-webhook",
		"bot_user_id":  "U0BOT",
		"team":         map[string]any{"id": "T0123", "name": "Acme"},
		"incoming_webhook": map[string]any{
			"channel_id": "C0123", "channel": "#deploys", "url": "https://hooks.slack.com/services/T0/B0/X",
		},
	}))

	installation, err := slack.Install(client.Context(), "code-1")
	if err != nil {
		t.Fatal(err)
	}

	want := &slack.Installation{
		BotToken:  "xoxb-installed",
		BotUserID: "U0BOT",
		TeamID:    "T0123",
		TeamName:  "Acme",
		Scopes:    []string{"chat:write", "incoming-webhook"},
		Webhook:   slack.Webhook{ChannelID: "C0123", Channel: "#deploys", URL: "https://hooks.slack.com/services/T0/B0/X"},
	}
	if diff := cmp.Diff(want, installation); diff != "" {
		t.Errorf("installation mismatch (-want +got):\n%s", diff)
	}
	sent := api.Sent()
	wantForm := map[string]any{"code": "code-1", "client_id": "123.456", "client_secret": "client-secret"}
	if len(sent) != 1 || sent[0].Method != http.MethodPost || !cmp.Equal(sent[0].Data(), wantForm) {
		t.Fatalf("Slack got %+v, want one form post of %v", sent, wantForm)
	}
}

func TestInstallReportsSlacksRefusal(t *testing.T) {
	for _, c := range []struct {
		answer httpclienttest.Answer
		code   string
	}{
		{httpclienttest.JSON(map[string]any{"ok": false, "error": "invalid_code"}), "invalid_code"},
		{httpclienttest.Status(503), ""},
	} {
		client := distributed(t)
		httpclienttest.New(client).Respond("slack.com/*", c.answer)

		installation, err := slack.Install(client.Context(), "used")

		var refused *slack.RejectedError
		if installation != nil || !errors.As(err, &refused) || refused.Code != c.code {
			t.Errorf("got %v, %v; want a refusal with code %q", installation, err, c.code)
		}
	}
}

func TestInstallNeedsTheAppsCredentials(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config()})
	api := httpclienttest.New(client)

	if _, err := slack.Install(client.Context(), "code-1"); err == nil {
		t.Error("Install succeeded without SLACK_CLIENT_ID and SLACK_CLIENT_SECRET")
	}
	api.AssertNothingSent()
}
