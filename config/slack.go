package config

import "time"

// Slack holds the Slack app credentials used to post notifications, verify
// interactive callbacks, and run Slack's OAuth installation flow.
type Slack struct {
	// BotToken authenticates bot messages sent to channel routes that do not
	// supply their own token, read from SLACK_BOT_TOKEN, or from
	// SLACK_BOT_USER_OAUTH_TOKEN when SLACK_BOT_TOKEN is unset.
	BotToken string
	// SigningSecret verifies signatures on incoming Slack interaction
	// requests, read from SLACK_SIGNING_SECRET.
	SigningSecret string
	// ClientID identifies the app during Slack's OAuth flow for installing it
	// into other workspaces, read from SLACK_CLIENT_ID.
	ClientID string
	// ClientSecret authenticates the app during Slack's OAuth flow, read from
	// SLACK_CLIENT_SECRET.
	ClientSecret string
	// Timeout limits how long a single HTTP request to Slack may take. Zero
	// defaults to 10 seconds.
	Timeout time.Duration
}

func slackFromEnv(env *Env) Slack {
	token, ok := env.Lookup("SLACK_BOT_TOKEN")
	if !ok {
		token = env.String("SLACK_BOT_USER_OAUTH_TOKEN", "")
	}

	return Slack{
		BotToken:      token,
		SigningSecret: env.String("SLACK_SIGNING_SECRET", ""),
		ClientID:      env.String("SLACK_CLIENT_ID", ""),
		ClientSecret:  env.String("SLACK_CLIENT_SECRET", ""),
	}
}
