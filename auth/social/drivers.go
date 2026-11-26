package social

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/socialdrivers"
)

// A Driver logs users in with one provider. An application adds providers
// under names of its own with laravel.Options.SocialProviders, and a package
// adds them with laravel.Registrar.SocialProvider:
//
//	SocialProviders: map[social.Provider]social.Driver{
//		"gitlab": social.OpenID{Issuer: "https://gitlab.com", ClientID: id, ClientSecret: secret},
//	},
//
// The drivers are [OpenID], for providers that support OpenID Connect, and
// [OAuth2], for other OAuth 2.0 providers.
type Driver interface {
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
	// basic sends the client's credentials to the token endpoint in HTTP
	// Basic authentication, rather than in the form.
	basic bool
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

// OpenID is a [Driver] for a provider that supports OpenID Connect, such as
// GitLab, Okta, Keycloak, or Auth0. Laravel reads the provider's
// authorization and token endpoints from the issuer's discovery document at
// Issuer + "/.well-known/openid-configuration", and the user's [Profile] from
// the claims of the ID token that the token endpoint returns: sub is
// [Profile.ID], preferred_username is [Profile.Nickname], picture is
// [Profile.Avatar], and name, email, and email_verified fill the fields of the
// same names. [Profile.Raw] holds every claim.
//
// The login fails with a [*ProviderError] if the discovery document or the ID
// token names another issuer, or if the ID token's audience is not ClientID.
type OpenID struct {
	// Issuer is the provider's issuer URL, such as https://gitlab.com or
	// https://keycloak.example.com/realms/acme.
	Issuer string
	// ClientID is the public OAuth client identifier. While it is empty,
	// [Redirect] and [User] fail with [ErrNotConfigured].
	ClientID string
	// ClientSecret is the private OAuth client secret.
	ClientSecret string
	// RedirectURI is the callback URL registered with the provider. A path
	// resolves against [config.App.URL]. When empty, Laravel uses
	// /auth/{provider}/callback.
	RedirectURI string
	// Scopes lists the scopes asked for on every login. When empty, Laravel
	// asks for openid, email, and profile.
	Scopes []string
}

// discovery is the part of an OpenID Connect discovery document that
// social login reads.
type discovery struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	AuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
}

func (o OpenID) flow(ctx context.Context, provider Provider) (*flow, error) {
	if o.ClientID == "" {
		return nil, &notConfigured{fmt.Sprintf("set the ClientID of the %s social provider to log in with it", provider)}
	}
	issuer := strings.TrimRight(o.Issuer, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, providerError(provider, "%s's issuer %q is invalid: %v", provider.label(), o.Issuer, err)
	}
	req.Header.Set("Accept", "application/json")
	status, body, err := send(ctx, req)
	if err != nil {
		return nil, providerError(provider, "couldn't fetch %s's discovery document: %v", provider.label(), err)
	}
	var found discovery
	if status < 200 || status > 299 || json.Unmarshal(body, &found) != nil {
		return nil, providerError(provider, "%s's discovery document is invalid, with HTTP %d: %s", provider.label(), status, body)
	}
	if strings.TrimRight(found.Issuer, "/") != issuer {
		return nil, providerError(provider, "%s's discovery document is for another issuer: %q", provider.label(), found.Issuer)
	}
	if found.Authorization == "" || found.Token == "" {
		return nil, providerError(provider, "%s's discovery document has no authorization or token endpoint", provider.label())
	}

	scopes := o.Scopes
	if len(scopes) == 0 {
		scopes = openIDScopes
	}

	return &flow{
		client:       config.OAuthClient{ClientID: o.ClientID, ClientSecret: o.ClientSecret, RedirectURI: o.RedirectURI},
		authorizeURL: found.Authorization,
		tokenURL:     found.Token,
		scopes:       scopes,
		// OpenID Connect Core 9 makes client_secret_basic the default.
		basic: len(found.AuthMethods) == 0 || slices.Contains(found.AuthMethods, "client_secret_basic"),
		profile: func(ctx context.Context, issued *tokens) (*Profile, error) {
			claims, err := idTokenClaims(provider, issued)
			if err != nil {
				return nil, err
			}
			if claimed := text(claims, "iss"); strings.TrimRight(claimed, "/") != issuer {
				return nil, untrusted(provider, "iss", claimed)
			}
			if err := checkAudience(provider, claims, o.ClientID); err != nil {
				return nil, err
			}
			if _, err := required(provider, claims, "sub"); err != nil {
				return nil, err
			}
			profile := claimsProfile(claims)
			profile.Provider, profile.Token = provider, issued.token()

			return profile, nil
		},
	}, nil
}

// OAuth2 is a [Driver] for an OAuth 2.0 provider that doesn't support OpenID
// Connect, such as Discord. After the token exchange, Laravel calls User with
// the access token to read the user's [Profile], then sets the profile's
// Provider and Token fields itself:
//
//	"discord": social.OAuth2{
//		AuthorizeURL: "https://discord.com/oauth2/authorize",
//		TokenURL:     "https://discord.com/api/oauth2/token",
//		Scopes:       []string{"identify", "email"},
//		ClientID:     env.String("DISCORD_CLIENT_ID", ""),
//		ClientSecret: env.String("DISCORD_CLIENT_SECRET", ""),
//		User:         sociallogin.DiscordUser,
//	},
//
// Laravel sends the client's credentials to TokenURL in the form, as
// client_id and client_secret. The login fails with a [*ProviderError] if
// User returns an error or a profile without an ID. [Redirect] and [User]
// panic if User is nil.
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
	// token in token, such as with [UserInfo]. Set [Profile.EmailVerified]
	// only from a field in which the provider says it verified the address.
	User func(ctx context.Context, token Token) (*Profile, error)
}

func (o OAuth2) flow(ctx context.Context, provider Provider) (*flow, error) {
	if o.User == nil {
		panic(fmt.Sprintf("social: the %s social provider's OAuth2 has no User function: set User, such as to social.UserInfo with the provider's user info URL", provider))
	}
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
// claims, mapped to the [Profile] as [OpenID] maps an ID token's claims. The
// function returns an error if the endpoint fails or returns no sub claim.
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

		return claimsProfile(claims), nil
	}
}

// claimsProfile returns the profile that OpenID Connect's standard claims
// describe.
func claimsProfile(claims map[string]any) *Profile {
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
	}
}

// driverOf returns the driver of provider: one the application or a package
// added, or else Laravel's.
func driverOf(ctx context.Context, provider Provider) (Driver, bool) {
	if app, ok := scope.Find[interface{ Services() []any }](ctx); ok {
		for _, service := range app.Services() {
			if drivers, ok := service.(socialdrivers.Drivers); ok {
				if driver, ok := drivers[string(provider)]; ok {
					return driver.(Driver), true
				}
			}
		}
	}
	driver, ok := builtins[provider]

	return driver, ok
}
