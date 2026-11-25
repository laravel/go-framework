package slack

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"go.laravel.com/config"
)

// An Installation is your app in a workspace that added it through
// Slack's OAuth flow, as [Install] returns it.
type Installation struct {
	// BotToken posts to the workspace. Give it to a [Route] as its Token,
	// and store it encrypted.
	BotToken string
	// BotUserID is your app's bot user in the workspace.
	BotUserID string
	// TeamID and TeamName name the workspace.
	TeamID   string
	TeamName string
	// Scopes are the bot token's scopes, such as chat:write.
	Scopes []string
	// Webhook is the channel that the person who added the app picked on
	// Slack's consent screen, when the app asked for the incoming-webhook
	// scope.
	Webhook Webhook
}

// A Webhook is an incoming webhook that an installation created.
type Webhook struct {
	// ChannelID and Channel name the channel, as in C0123ABCDEF and
	// #deploys.
	ChannelID string
	Channel   string
	// URL posts to the channel with no token.
	URL string
}

// AuthorizeURL returns the URL of Slack's consent screen, which adds your
// app to a workspace with the bot scopes, then sends the person back to
// your app's redirect URL with state and a code for [Install]:
//
//	return web.Redirect(slack.AuthorizeURL(r, state, "chat:write", "incoming-webhook"))
//
// state is a random value that your callback checks, so another site
// can't connect its own workspace to your user's account. It panics when
// SLACK_CLIENT_ID isn't set.
func AuthorizeURL(ctx context.Context, state string, scopes ...string) string {
	cfg := config.From(ctx).Slack
	if cfg.ClientID == "" {
		panic("slack.AuthorizeURL needs your Slack app's client ID: set SLACK_CLIENT_ID")
	}
	query := url.Values{"client_id": {cfg.ClientID}, "scope": {strings.Join(scopes, ",")}, "state": {state}}

	return "https://slack.com/oauth/v2/authorize?" + query.Encode()
}

// Install trades the code that Slack's consent screen sent back for the
// workspace's bot token, with Slack's oauth.v2.access. It fails when
// SLACK_CLIENT_ID or SLACK_CLIENT_SECRET isn't set, or when Slack refuses
// the code, such as one already used, with a [*RejectedError].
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
	var answer struct {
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
	if err := res.JSON(&answer); err != nil {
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
