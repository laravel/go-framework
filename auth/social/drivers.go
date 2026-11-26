package social

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/socialdrivers"
)

// A driver logs users in with one provider: one of Laravel's, or an [OAuth2]
// provider the application adds.
type driver interface {
	// flow returns how provider logs users in, or a notConfigured error.
	flow(ctx context.Context, provider Provider) (*flow, error)
}

// A flow is how one provider logs users in.
type flow struct {
	client       config.OAuthClient
	authorizeURL string
	tokenURL     string
	// scopes are asked for on every login.
	scopes []string
	// profile returns the user's profile from the token endpoint's
	// response.
	profile func(ctx context.Context, issued *tokens) (*Profile, error)
}

// notConfigured is the error of a provider without credentials. Its
// warning tells the developer what to set.
type notConfigured struct {
	warning string
}

func (e *notConfigured) Error() string {
	return e.warning
}

// OAuth2 is an OAuth 2.0 provider that an application adds under a name of
// its own with laravel.Options.SocialProviders, or a package adds with
// laravel.Registrar.SocialProvider, such as GitLab:
//
//	"gitlab": social.OAuth2{
//		AuthorizeURL: "https://gitlab.com/oauth/authorize",
//		TokenURL:     "https://gitlab.com/oauth/token",
//		Scopes:       []string{"openid", "profile", "email"},
//		ClientID:     env.String("GITLAB_CLIENT_ID", ""),
//		ClientSecret: env.String("GITLAB_CLIENT_SECRET", ""),
//		User:         social.UserInfo("https://gitlab.com/oauth/userinfo"),
//	},
//
// After the token exchange, Laravel calls User with the access token to read
// the user's [Profile], then sets the profile's Provider and Token fields
// itself. Laravel sends the client's credentials to TokenURL in the form, as
// client_id and client_secret. The login fails with a [*ProviderError] if
// User returns an error or a profile without an ID.
type OAuth2 struct {
	// AuthorizeURL is where the provider asks the user to approve your
	// application. It may hold query parameters of its own.
	AuthorizeURL string
	// TokenURL is where Laravel exchanges the callback's code for tokens.
	TokenURL string
	// Scopes lists the scopes asked for on every login.
	Scopes []string
	// ClientID is the public OAuth client identifier. While it is empty,
	// [Redirect] and [User] fail with [ErrNotConfigured].
	ClientID string
	// ClientSecret is the private OAuth client secret.
	ClientSecret string
	// RedirectURI is the callback URL registered with the provider. A path
	// resolves against [config.App.URL]. When empty, Laravel uses
	// /auth/{provider}/callback.
	RedirectURI string
	// User reads the user's profile from the provider's API with the access
	// token in token, such as with [UserInfo]. It is required. Set
	// [Profile.EmailVerified] only from a field in which the provider says
	// it verified the address.
	User func(ctx context.Context, token Token) (*Profile, error)
}

func (o OAuth2) flow(ctx context.Context, provider Provider) (*flow, error) {
	if o.ClientID == "" {
		return nil, &notConfigured{fmt.Sprintf("set the ClientID of the %s social provider to log in with it", provider)}
	}

	return &flow{
		client:       config.OAuthClient{ClientID: o.ClientID, ClientSecret: o.ClientSecret, RedirectURI: o.RedirectURI},
		authorizeURL: o.AuthorizeURL,
		tokenURL:     o.TokenURL,
		scopes:       o.Scopes,
		profile: func(ctx context.Context, issued *tokens) (*Profile, error) {
			token := issued.token()
			found, err := o.User(ctx, token)
			if err != nil {
				return nil, providerError(provider, "couldn't fetch the %s profile: %v", provider.label(), err)
			}
			if found == nil || found.ID == "" {
				return nil, providerError(provider, "the %s profile has no ID", provider.label())
			}
			profile := *found
			profile.Provider, profile.Token = provider, token

			return &profile, nil
		},
	}, nil
}

// UserInfo returns an [OAuth2.User] function that reads the user's profile
// from url, a user info endpoint that returns OpenID Connect's standard
// claims: sub is [Profile.ID], preferred_username is [Profile.Nickname],
// picture is [Profile.Avatar], and name, email, and email_verified fill the
// fields of the same names. [Profile.Raw] holds every claim. The function
// returns an error if the endpoint fails or returns no sub claim.
func UserInfo(url string) func(ctx context.Context, token Token) (*Profile, error) {
	return func(ctx context.Context, token Token) (*Profile, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token.Access)
		req.Header.Set("Accept", "application/json")

		status, body, err := send(ctx, req)
		if err != nil {
			return nil, err
		}
		if status < 200 || status > 299 {
			return nil, fmt.Errorf("HTTP %d: %s", status, body)
		}
		var claims map[string]any
		if err := json.Unmarshal(body, &claims); err != nil {
			return nil, err
		}
		if text(claims, "sub") == "" {
			return nil, errors.New("the user info has no sub")
		}
		verified := false
		switch claim := claims["email_verified"].(type) {
		case bool:
			verified = claim
		case string:
			verified = claim == "true"
		}

		return &Profile{
			ID:            text(claims, "sub"),
			Name:          text(claims, "name"),
			Nickname:      text(claims, "preferred_username"),
			Email:         text(claims, "email"),
			EmailVerified: verified && text(claims, "email") != "",
			Avatar:        text(claims, "picture"),
			Raw:           claims,
		}, nil
	}
}

// driverOf returns the driver of provider: one the application or a package
// added, or else Laravel's.
func driverOf(ctx context.Context, provider Provider) (driver, bool) {
	if app, ok := scope.Find[interface{ Services() []any }](ctx); ok {
		for _, service := range app.Services() {
			if drivers, ok := service.(socialdrivers.Drivers); ok {
				if added, ok := drivers[string(provider)]; ok {
					return added.(OAuth2), true
				}
			}
		}
	}
	builtin, ok := builtins[provider]

	return builtin, ok
}
