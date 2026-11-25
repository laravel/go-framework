// Package social lets users log in with their Google, GitHub, or Microsoft
// account. [Redirect] sends the user to the provider, and [User], on the
// callback route, checks the response that comes back and returns the
// user's profile. The application finds or creates its own user from the
// profile, then logs them in with auth.Login.
//
// Both routes need a session, so they go in the web group:
//
//	route.Get("/auth/{provider}/redirect", func(r *web.Request) *web.Response {
//		return social.Redirect(r, social.Provider(r.PathValue("provider")))
//	})
//	route.Get("/auth/{provider}/callback", func(r *web.Request) *web.Response {
//		profile, err := social.User(r, social.Provider(r.PathValue("provider")))
//		if err != nil {
//			return web.Fail(err)
//		}
//		// Find or create the user by profile.Provider and profile.ID, then
//		// log them in.
//	})
package social

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/inertia"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// A Provider is a service users log in with. Converting a route parameter
// to one is safe: [Redirect] and [User] answer any name other than google,
// github, or microsoft with a 404.
type Provider string

const (
	// Google accounts, through OpenID Connect.
	Google Provider = "google"
	// GitHub accounts, through OAuth.
	GitHub Provider = "github"
	// Microsoft work, school, and personal accounts, through OpenID Connect.
	Microsoft Provider = "microsoft"
)

// A Profile is what the provider said about the user who logged in.
type Profile struct {
	// Provider is the provider the user logged in with.
	Provider Provider
	// ID is the user's ID at the provider, which never changes. Look users
	// up by it and Provider, never by email alone.
	ID string
	// Name is the user's full name.
	Name string
	// Nickname is the user's GitHub username. Google and Microsoft have none.
	Nickname string
	// Email is the user's email address, whether or not the provider
	// verified it. Match accounts by [Profile.VerifiedEmail] instead.
	Email string
	// EmailVerified reports whether the provider verified that the user
	// owns Email.
	EmailVerified bool
	// Avatar is the URL of the user's picture, from Google and GitHub.
	Avatar string
	// Token is the access token, for calling the provider's API as the user.
	Token Token
	// Raw is everything the provider said about the user: the ID token's
	// claims for Google and Microsoft, and the /user response for GitHub.
	Raw map[string]any
}

// VerifiedEmail returns the user's email address when the provider verified
// that the user owns it, and otherwise "". Link existing accounts only by
// this address: an unverified one could be anyone's.
func (p *Profile) VerifiedEmail() string {
	if !p.EmailVerified {
		return ""
	}

	return p.Email
}

// A Token is what the provider issued for calling its API as the user.
// Printing it hides the tokens, but encoding it as JSON doesn't, so encrypt
// it before you store it.
type Token struct {
	// Access is the access token.
	Access string `json:"access"`
	// Refresh is the refresh token, when the provider issued one.
	Refresh string `json:"refresh,omitempty"`
	// ExpiresAt is when the access token expires, or zero when the provider
	// didn't say.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// Scopes are the scopes the user granted.
	Scopes []string `json:"scopes"`
}

// String describes the token without its secrets.
func (t Token) String() string {
	return fmt.Sprintf("{Access:[redacted] Refresh:%s ExpiresAt:%s Scopes:%v}", redacted(t.Refresh), t.ExpiresAt, t.Scopes)
}

// GoString describes the token without its secrets, for %#v.
func (t Token) GoString() string {
	return "social.Token" + t.String()
}

func redacted(secret string) string {
	if secret == "" {
		return `""`
	}

	return "[redacted]"
}

var (
	// ErrNotConfigured is the error for a provider whose client ID or secret
	// isn't set. It is a 404 that says only "Not Found", so visitors don't
	// learn how the application is configured, and a warning in the log
	// names the variables to set.
	ErrNotConfigured = &web.Error{Status: http.StatusNotFound}
	// ErrDenied is the error for a user who cancelled at the provider, a 403.
	ErrDenied = &web.Error{Status: http.StatusForbidden, Message: "The login was cancelled."}
	// ErrInvalidState is the error for a callback that doesn't belong to a
	// login this session started, such as an old callback URL opened again,
	// a 403.
	ErrInvalidState = &web.Error{Status: http.StatusForbidden, Message: "The login has expired. Please try again."}
)

// A ProviderError says the provider failed or sent a response that can't be
// trusted. It is a 502, and the request reports it, so the log has Reason.
type ProviderError struct {
	Provider Provider
	Reason   string
}

func (e *ProviderError) Error() string {
	return "social: " + e.Reason
}

// StatusCode returns 502 Bad Gateway.
func (e *ProviderError) StatusCode() int {
	return http.StatusBadGateway
}

func providerError(provider Provider, format string, args ...any) error {
	return &ProviderError{Provider: provider, Reason: fmt.Sprintf(format, args...)}
}

// Options adds to a redirect to the provider.
type Options struct {
	// Scopes are asked for as well as the provider's defaults, such as repo
	// for access to the user's GitHub repositories.
	Scopes []string
	// Params go on the provider's authorization URL, such as prompt or
	// login_hint. RedirectWith panics on one that social login sets itself:
	// client_id, redirect_uri, response_type, scope, state, code_challenge,
	// or code_challenge_method.
	Params url.Values
}

// reserved are the parameters social login sets on the authorization URL.
var reserved = []string{"client_id", "redirect_uri", "response_type", "scope", "state", "code_challenge", "code_challenge_method"}

// Redirect sends the user to the provider to log in, asking for their
// profile and email address. From an Inertia visit, such as a <Link>, it
// answers with a 409 and X-Inertia-Location, so the browser leaves for the
// provider with a full page load.
//
// It fails with [ErrNotConfigured] when the provider's credentials aren't
// set, and panics on a route without a session.
func Redirect(r *web.Request, provider Provider) *web.Response {
	return RedirectWith(r, provider, Options{})
}

// RedirectWith is [Redirect] with more scopes or authorization parameters:
//
//	return social.RedirectWith(r, social.GitHub, social.Options{Scopes: []string{"repo"}})
func RedirectWith(r *web.Request, provider Provider, options Options) *web.Response {
	for name := range options.Params {
		if slices.Contains(reserved, name) {
			panic(fmt.Sprintf("social: social login sets the %s parameter itself", name))
		}
	}
	if _, ok := providers[provider]; !ok {
		return web.Abort(http.StatusNotFound)
	}
	if _, faked := fakeOf(r.Context(), provider); faked {
		return inertia.Location("https://social.fake/" + string(provider) + "/authorize")
	}
	client, err := clientOf(r, provider)
	if err != nil {
		return web.Fail(err)
	}

	login := pendingLogin{State: rand.Text(), Verifier: rand.Text() + rand.Text(), CallbackURL: callbackURL(r, provider, client)}
	scopes := slices.Clone(providers[provider].scopes)
	for _, scope := range options.Scopes {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	challenge := sha256.Sum256([]byte(login.Verifier))
	query := url.Values{
		"client_id":             {client.ClientID},
		"redirect_uri":          {login.CallbackURL},
		"response_type":         {"code"},
		"scope":                 {strings.Join(scopes, " ")},
		"state":                 {login.State},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	for name, values := range options.Params {
		query[name] = values
	}

	r.Session().Put(sessionKey(provider), login)

	return inertia.Location(providers[provider].authorizeURL(config.From(r).Social) + "?" + query.Encode())
}

// User returns the profile of the user the provider sent back to the
// callback route. Each login's callback works once.
//
// It fails with [ErrDenied] when the user cancelled, [ErrInvalidState] when
// the callback doesn't match a login this session started,
// [ErrNotConfigured] when the provider's credentials aren't set, and a
// [*ProviderError] when the provider reports an error or its response
// doesn't check out. It panics on a route without a session.
func User(r *web.Request, provider Provider) (*Profile, error) {
	if _, ok := providers[provider]; !ok {
		return nil, &web.Error{Status: http.StatusNotFound}
	}
	if fake, faked := fakeOf(r.Context(), provider); faked {
		return fake.profile, fake.err
	}
	client, err := clientOf(r, provider)
	if err != nil {
		return nil, err
	}
	login, code, err := callback(r, provider)
	if err != nil {
		return nil, err
	}

	tokens, err := exchange(r.Context(), provider, config.From(r).Social, client, login, code)
	if err != nil {
		return nil, err
	}

	return profileOf(r.Context(), provider, client, tokens, config.From(r).App.Name)
}

// A pendingLogin is a login waiting for its callback, kept in the session.
type pendingLogin struct {
	State       string `json:"state"`
	Verifier    string `json:"verifier"`
	CallbackURL string `json:"callback_url"`
}

// callback checks the callback's query against the session's pending login,
// which it pulls so each state works once, and returns the login with the
// callback's code.
func callback(r *web.Request, provider Provider) (pendingLogin, string, error) {
	s := r.Session()
	login, ok := s.Value[pendingLogin](sessionKey(provider))
	s.Forget(sessionKey(provider))
	query := r.URL.Query()

	if reason := query.Get("error"); reason != "" {
		if reason == "access_denied" {
			return pendingLogin{}, "", ErrDenied
		}
		if description := query.Get("error_description"); description != "" {
			reason += ": " + description
		}

		return pendingLogin{}, "", providerError(provider, "%s returned %s to the callback", provider.label(), reason)
	}

	state, code := query.Get("state"), query.Get("code")
	if !ok || code == "" || subtle.ConstantTimeCompare([]byte(state), []byte(login.State)) != 1 {
		return pendingLogin{}, "", ErrInvalidState
	}

	return login, code, nil
}

// clientOf returns the provider's OAuth client, or ErrNotConfigured with a
// warning that names the variables to set.
func clientOf(r *web.Request, provider Provider) (*config.OAuthClient, error) {
	client := providers[provider].client(config.From(r).Social)
	if client == nil {
		prefix := strings.ToUpper(string(provider))
		slog.WarnContext(r, fmt.Sprintf("set %s_CLIENT_ID and %s_CLIENT_SECRET to log in with %s", prefix, prefix, provider.label()))

		return nil, ErrNotConfigured
	}

	return client, nil
}

func callbackURL(r *web.Request, provider Provider, client *config.OAuthClient) string {
	if client.RedirectURI != "" {
		return urls.To(r, client.RedirectURI)
	}

	return urls.To(r, "/auth/"+string(provider)+"/callback")
}

func sessionKey(provider Provider) string {
	return "_social." + string(provider)
}

// fakeKey is the context key of the fakes [Fake] and [FakeDenied] set.
type fakeKey struct{}

// A fake is the outcome of a faked login.
type fake struct {
	profile *Profile
	err     error
}

// Fake returns a context in which logins with provider skip the provider:
// [Redirect] sends the user to https://social.fake/{provider}/authorize,
// and [User] returns profile, with its Provider set, without checking the
// session or the credentials. laraveltest's FakeSocial uses it:
//
//	client.FakeSocial(social.Google, &social.Profile{ID: "google-123", Email: "taylor@laravel.com", EmailVerified: true})
func Fake(ctx context.Context, provider Provider, profile *Profile) context.Context {
	faked := *profile
	faked.Provider = provider

	return withFake(ctx, provider, fake{profile: &faked})
}

// FakeDenied returns a context in which logins with provider skip the
// provider, as [Fake] does, and [User] fails with [ErrDenied], as when the
// user cancels.
func FakeDenied(ctx context.Context, provider Provider) context.Context {
	return withFake(ctx, provider, fake{err: ErrDenied})
}

func withFake(ctx context.Context, provider Provider, outcome fake) context.Context {
	// A copy leaves the contexts that already hold fakes as they are.
	fakes := map[Provider]fake{provider: outcome}
	if outer, ok := ctx.Value(fakeKey{}).(map[Provider]fake); ok {
		for other, faked := range outer {
			if other != provider {
				fakes[other] = faked
			}
		}
	}

	return context.WithValue(ctx, fakeKey{}, fakes)
}

func fakeOf(ctx context.Context, provider Provider) (fake, bool) {
	fakes, _ := ctx.Value(fakeKey{}).(map[Provider]fake)
	outcome, ok := fakes[provider]

	return outcome, ok
}
