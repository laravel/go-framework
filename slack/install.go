package slack

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"go.laravel.com/config"
)

// Installation holds the OAuth credentials and workspace details returned by
// [Install] after a workspace adds your Slack app.
type Installation struct {
	// BotToken authorizes API calls to the workspace. Pass it in [Route.Token]
	// and store it encrypted at rest.
	BotToken string
	// BotUserID is your app's bot user ID in the workspace.
	BotUserID string
	// TeamID is the Slack ID of the workspace that installed the app.
	TeamID string
	// TeamName is the display name of the workspace.
	TeamName string
	// Scopes lists the OAuth scopes granted to BotToken, such as "chat:write".
	Scopes []string
	// Webhook holds the incoming webhook created on Slack's consent screen
	// when the app requested the "incoming-webhook" scope.
	Webhook Webhook
}

// Webhook describes an incoming webhook created during a Slack OAuth
// installation.
type Webhook struct {
	// ChannelID is the Slack channel ID, such as "C0123ABCDEF".
	ChannelID string
	// Channel is the channel name, such as "#deploys".
	Channel string
	// URL posts messages directly to the channel without a bot token.
	URL string
}

// AuthorizeURL builds the Slack OAuth consent URL for the requested bot scopes.
// After approval, Slack redirects back to your app's redirect URL with state
// and an authorization code to pass to [Install]:
//
//	return web.Redirect(slack.AuthorizeURL(r, state, "chat:write", "incoming-webhook"))
//
// Pass a random state value and verify it in your callback to prevent CSRF.
// AuthorizeURL panics if ctx does not carry an application scope or if
// SLACK_CLIENT_ID is empty.
func AuthorizeURL(ctx context.Context, state string, scopes ...string) string {
	cfg := config.From(ctx).Slack
	if cfg.ClientID == "" {
		panic("slack.AuthorizeURL needs your Slack app's client ID: set SLACK_CLIENT_ID")
	}
	query := url.Values{"client_id": {cfg.ClientID}, "scope": {strings.Join(scopes, ",")}, "state": {state}}

	return "https://slack.com/oauth/v2/authorize?" + query.Encode()
}

// Install exchanges an OAuth authorization code from Slack's consent screen
// for a workspace [Installation] via oauth.v2.access.
//
// Install returns an error if SLACK_CLIENT_ID or SLACK_CLIENT_SECRET is not
// configured, if the HTTP request fails, or if Slack rejects the code (as a
// [*RejectedError]). Install panics if ctx does not carry an application scope.
func Install(ctx context.Context, code string) (*Installation, error) {
	cfg := config.From(ctx).Slack
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("slack: Install needs your Slack app's credentials: set SLACK_CLIENT_ID and SLACK_CLIENT_SECRET")
	}
	res, err := client(cfg).
		Form(url.Values{"code": {code}, "client_id": {cfg.ClientID}, "client_secret": {cfg.ClientSecret}}).
		Post(ctx, "https://slack.com/api/oauth.v2.access")
	if err != nil {
		return nil, fmt.Errorf("slack: couldn't reach Slack to install the app: %w", err)
	}
	type installAnswer struct {
		OK          bool   `json:"ok"`
		Error       string `json:"error"`
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		BotUserID   string `json:"bot_user_id"`
		Team        struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"team"`
		IncomingWebhook struct {
			ChannelID string `json:"channel_id"`
			Channel   string `json:"channel"`
			URL       string `json:"url"`
		} `json:"incoming_webhook"`
	}
	if !res.Successful() {
		return nil, &RejectedError{Status: res.Status, Err: fmt.Errorf("slack: Slack refused the installation with HTTP %d", res.Status)}
	}
	answer, err := res.JSON[installAnswer]()
	if err != nil {
		return nil, fmt.Errorf("slack: Slack's answer doesn't decode: %w", err)
	}
	if !answer.OK {
		return nil, &RejectedError{Status: res.Status, Code: answer.Error, Err: fmt.Errorf("slack: Slack refused the installation: %s", answer.Error)}
	}

	installation := &Installation{
		BotToken:  answer.AccessToken,
		BotUserID: answer.BotUserID,
		TeamID:    answer.Team.ID,
		TeamName:  answer.Team.Name,
		Webhook:   Webhook(answer.IncomingWebhook),
	}
	if answer.Scope != "" {
		installation.Scopes = strings.Split(answer.Scope, ",")
	}

	return installation, nil
}
