package config

import "strings"

// Social holds the OAuth client credentials for social login providers. Each
// provider pointer stays nil until both its client ID and client secret are
// set.
type Social struct {
	// Google holds Google's OAuth client, read from GOOGLE_CLIENT_ID,
	// GOOGLE_CLIENT_SECRET, and GOOGLE_REDIRECT_URI.
	Google *OAuthClient
	// GitHub holds GitHub's OAuth app, read from GITHUB_CLIENT_ID,
	// GITHUB_CLIENT_SECRET, and GITHUB_REDIRECT_URI.
	GitHub *OAuthClient
	// GitHubURL is the address of a GitHub Enterprise Server that GitHub
	// users log in through, such as https://github.example.com, read from
	// GITHUB_URL. When empty, they log in through github.com.
	GitHubURL string
	// Microsoft holds Microsoft's app registration, read from
	// MICROSOFT_CLIENT_ID, MICROSOFT_CLIENT_SECRET, and
	// MICROSOFT_REDIRECT_URI.
	Microsoft *OAuthClient
	// MicrosoftTenant selects the Microsoft tenant users sign in through, read
	// from MICROSOFT_TENANT: common (work, school, and personal accounts),
	// organizations, consumers, or a specific tenant ID.
	MicrosoftTenant string
}

// OAuthClient holds the OAuth credentials issued by a provider's developer
// console.
type OAuthClient struct {
	// ClientID is the public OAuth client identifier.
	ClientID string
	// ClientSecret is the private OAuth client secret.
	ClientSecret string
	// RedirectURI is the callback URL registered with the provider. A path
	// such as /login/google/callback resolves against the request's host.
	// When empty, Laravel uses /auth/{provider}/callback.
	RedirectURI string
}

func socialFromEnv(env *Env) Social {
	return Social{
		Google:          oauthClientFromEnv(env, "GOOGLE"),
		GitHub:          oauthClientFromEnv(env, "GITHUB"),
		GitHubURL:       strings.TrimRight(env.String("GITHUB_URL", ""), "/"),
		Microsoft:       oauthClientFromEnv(env, "MICROSOFT"),
		MicrosoftTenant: env.String("MICROSOFT_TENANT", "common"),
	}
}

func oauthClientFromEnv(env *Env, prefix string) *OAuthClient {
	id, hasID := env.Lookup(prefix + "_CLIENT_ID")
	secret, hasSecret := env.Lookup(prefix + "_CLIENT_SECRET")
	if !hasID || !hasSecret {
		return nil
	}

	return &OAuthClient{ClientID: id, ClientSecret: secret, RedirectURI: env.String(prefix+"_REDIRECT_URI", "")}
}
