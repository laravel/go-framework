package social_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth/social"
	"go.laravel.com/config"
	"go.laravel.com/httpclient"
	"go.laravel.com/laraveltest"
	"go.laravel.com/webtest"
)

// An oauthServer is a provider on a local HTTP server. It serves OpenID
// Connect discovery, a token endpoint that checks the client and the PKCE
// verifier, and the user's profile.
type oauthServer struct {
	*httptest.Server
	// discovery is the discovery document, or nil to serve none.
	discovery map[string]any
	// claims are the ID token's claims. The token endpoint sends no ID token
	// when nil.
	claims map[string]any
	// profile is what the user info and API endpoints send.
	profile map[string]any
	// basic says the token endpoint expects the client in HTTP Basic
	// authentication, rather than the form.
	basic bool

	challenge string
	exchanged url.Values
	bearer    string
}

func newOAuthServer(t *testing.T) *oauthServer {
	s := &oauthServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		if s.discovery == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.MarshalWrite(w, s.discovery)
	})
	token := func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.exchanged = r.PostForm
		id, secret, basic := r.BasicAuth()
		if !basic {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		verifier := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		switch {
		case basic != s.basic || id != "gitlab-client" || secret != "gitlab-secret":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.MarshalWrite(w, map[string]string{"error": "invalid_client"})
		case r.PostForm.Get("code") != "the-code" || base64.RawURLEncoding.EncodeToString(verifier[:]) != s.challenge:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.MarshalWrite(w, map[string]string{"error": "invalid_grant"})
		default:
			issued := map[string]any{"access_token": "access-123", "token_type": "Bearer", "expires_in": 7200, "scope": "openid email"}
			if s.claims != nil {
				issued["id_token"] = idToken(s.claims)
			}
			_ = json.MarshalWrite(w, issued)
		}
	}
	mux.HandleFunc("POST /oauth/token", token)
	mux.HandleFunc("POST /login/oauth/access_token", token)
	profile := func(w http.ResponseWriter, r *http.Request) {
		s.bearer = r.Header.Get("Authorization")
		if s.bearer != "Bearer access-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.MarshalWrite(w, s.profile)
	}
	mux.HandleFunc("GET /oauth/userinfo", profile)
	mux.HandleFunc("GET /api/v3/user", profile)
	mux.HandleFunc("GET /api/v3/user/emails", func(w http.ResponseWriter, r *http.Request) {
		_ = json.MarshalWrite(w, []map[string]any{{"email": "taylor@laravel.com", "primary": true, "verified": true}})
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)

	return s
}

// openID returns a discovery document for the server's issuer.
func (s *oauthServer) openID(authMethods ...string) map[string]any {
	document := map[string]any{
		"issuer":                 s.URL,
		"authorization_endpoint": s.URL + "/oauth/authorize?tenant=acme",
		"token_endpoint":         s.URL + "/oauth/token",
	}
	if len(authMethods) > 0 {
		document["token_endpoint_auth_methods_supported"] = authMethods
	}

	return document
}

// logInAt follows a login with a provider through s, from the redirect to
// the callback, and returns the authorization URL and the callback's
// response.
func (s *oauthServer) logInAt(t *testing.T, client *laraveltest.Client, provider string) (*url.URL, *webtest.Response) {
	t.Helper()

	authorize, err := url.Parse(client.Get("/auth/" + provider + "/redirect").AssertStatus(http.StatusFound).Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	s.challenge = authorize.Query().Get("code_challenge")
	callback := url.Values{"state": {authorize.Query().Get("state")}, "code": {"the-code"}}

	return authorize, client.Get("/auth/" + provider + "/callback?" + callback.Encode())
}

func withProviders(t *testing.T, providers map[social.Provider]social.Driver) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Routes: laravel.Routes{Web: routes}, SocialProviders: providers})
}

func TestOpenIDProvidersLogUsersInThroughTheirIssuer(t *testing.T) {
	server := newOAuthServer(t)
	server.discovery = server.openID()
	server.basic = true
	server.claims = map[string]any{
		"iss": server.URL, "aud": "gitlab-client", "sub": "4242", "name": "Taylor Otwell", "preferred_username": "taylor",
		"email": "taylor@laravel.com", "email_verified": true, "picture": "https://example.com/t.png", "groups": []any{"laravel"},
	}
	client := withProviders(t, map[social.Provider]social.Driver{
		"gitlab": social.OpenID{Issuer: server.URL, ClientID: "gitlab-client", ClientSecret: "gitlab-secret"},
	})

	authorize, res := server.logInAt(t, client, "gitlab")
	query := authorize.Query()
	if authorize.Host != strings.TrimPrefix(server.URL, "http://") || authorize.Path != "/oauth/authorize" || query.Get("tenant") != "acme" ||
		query.Get("client_id") != "gitlab-client" || query.Get("scope") != "openid email profile" || query.Get("redirect_uri") != "http://example.com/auth/gitlab/callback" ||
		query.Get("code_challenge_method") != "S256" {
		t.Fatalf("the authorization URL is %s", authorize)
	}

	profile := profileOf(t, res)
	if profile.Provider != "gitlab" || profile.ID != "4242" || profile.Name != "Taylor Otwell" || profile.Nickname != "taylor" ||
		profile.VerifiedEmail() != "taylor@laravel.com" || profile.Avatar != "https://example.com/t.png" || profile.Token.Access != "access-123" {
		t.Errorf("the profile is %+v", profile)
	}
	if groups, _ := profile.Raw["groups"].([]any); len(groups) != 1 || groups[0] != "laravel" {
		t.Errorf("Raw is %v, want the ID token's claims", profile.Raw)
	}
	if server.exchanged.Has("client_secret") || server.exchanged.Get("redirect_uri") != "http://example.com/auth/gitlab/callback" {
		t.Errorf("the token exchange sent %v, want the secret only in the Authorization header", server.exchanged)
	}

	client.Get("/auth/gitlab/callback?" + res.Request.URL.RawQuery).AssertForbidden()
}

func TestOpenIDProvidersAuthenticateTheClientAsTheIssuerSupports(t *testing.T) {
	tests := []struct {
		name    string
		methods []string
		basic   bool
	}{
		{"no methods listed", nil, true},
		{"basic and post", []string{"client_secret_post", "client_secret_basic"}, true},
		{"only post", []string{"client_secret_post"}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newOAuthServer(t)
			server.discovery = server.openID(test.methods...)
			server.basic = test.basic
			server.claims = map[string]any{"iss": server.URL, "aud": "gitlab-client", "sub": "4242"}
			client := withProviders(t, map[social.Provider]social.Driver{
				"gitlab": social.OpenID{Issuer: server.URL, ClientID: "gitlab-client", ClientSecret: "gitlab-secret"},
			})

			_, res := server.logInAt(t, client, "gitlab")
			if profile := profileOf(t, res); profile.ID != "4242" {
				t.Errorf("the profile is %+v", profile)
			}
		})
	}
}

func TestOpenIDProvidersThatCantBeTrustedFailTheLogin(t *testing.T) {
	tests := []struct {
		name      string
		discovery func(s *oauthServer) map[string]any
		claims    func(s *oauthServer) map[string]any
		reason    string
	}{
		{
			"another issuer's discovery document",
			func(s *oauthServer) map[string]any { d := s.openID(); d["issuer"] = "https://evil.example"; return d },
			nil,
			`discovery document is for another issuer: "https://evil.example"`,
		},
		{
			"another issuer's ID token",
			nil,
			func(s *oauthServer) map[string]any {
				return map[string]any{"iss": "https://evil.example", "aud": "gitlab-client", "sub": "1"}
			},
			"unexpected iss",
		},
		{
			"another client's ID token",
			nil,
			func(s *oauthServer) map[string]any {
				return map[string]any{"iss": s.URL, "aud": "someone-else", "sub": "1"}
			},
			"unexpected aud",
		},
		{"no ID token", nil, func(s *oauthServer) map[string]any { return nil }, "no valid ID token"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newOAuthServer(t)
			server.basic = true
			server.discovery = server.openID()
			if test.discovery != nil {
				server.discovery = test.discovery(server)
			}
			if test.claims != nil {
				server.claims = test.claims(server)
			}
			client := withProviders(t, map[social.Provider]social.Driver{
				"gitlab": social.OpenID{Issuer: server.URL, ClientID: "gitlab-client", ClientSecret: "gitlab-secret"},
			})

			var reported []error
			if test.discovery != nil {
				reported = client.Get("/auth/gitlab/redirect").AssertStatus(http.StatusBadGateway).Reported
			} else {
				_, res := server.logInAt(t, client, "gitlab")
				reported = res.AssertStatus(http.StatusBadGateway).Reported
			}
			if len(reported) != 1 || !strings.Contains(reported[0].Error(), test.reason) {
				t.Errorf("reported %v, want an error that says %q", reported, test.reason)
			}
		})
	}
}

func TestOAuth2ProvidersReadTheProfileWithTheirUserFunction(t *testing.T) {
	server := newOAuthServer(t)
	server.profile = map[string]any{"id": "80351110224678912", "username": "taylor", "verified": true, "email": "taylor@laravel.com"}
	var given social.Token
	client := withProviders(t, map[social.Provider]social.Driver{
		"discord": social.OAuth2{
			AuthorizeURL: server.URL + "/oauth/authorize?prompt=none",
			TokenURL:     server.URL + "/oauth/token",
			Scopes:       []string{"identify", "email"},
			ClientID:     "gitlab-client",
			ClientSecret: "gitlab-secret",
			User: func(ctx context.Context, token social.Token) (*social.Profile, error) {
				given = token
				res, err := httpclient.Token(token.Access).EnsureSuccessful().Get(ctx, server.URL+"/oauth/userinfo")
				if err != nil {
					return nil, err
				}
				var user struct {
					ID       string `json:"id"`
					Username string `json:"username"`
					Email    string `json:"email"`
					Verified bool   `json:"verified"`
				}
				if err := res.JSON(&user); err != nil {
					return nil, err
				}

				return &social.Profile{Provider: "someone-else", ID: user.ID, Nickname: user.Username, Email: user.Email, EmailVerified: user.Verified}, nil
			},
		},
	})

	authorize, res := server.logInAt(t, client, "discord")
	if query := authorize.Query(); authorize.Path != "/oauth/authorize" || query.Get("prompt") != "none" || query.Get("scope") != "identify email" {
		t.Errorf("the authorization URL is %s", authorize)
	}
	profile := profileOf(t, res)
	if profile.Provider != "discord" || profile.ID != "80351110224678912" || profile.Nickname != "taylor" || profile.VerifiedEmail() != "taylor@laravel.com" ||
		profile.Token.Access != "access-123" || profile.Token.ExpiresAt.IsZero() {
		t.Errorf("the profile is %+v", profile)
	}
	if given.Access != "access-123" || server.exchanged.Get("client_secret") != "gitlab-secret" {
		t.Errorf("User got %#v after an exchange that sent %v", given, server.exchanged)
	}
}

func TestOAuth2UserFunctionsThatFailFailTheLogin(t *testing.T) {
	tests := []struct {
		name   string
		user   func(ctx context.Context, token social.Token) (*social.Profile, error)
		reason string
	}{
		{"an error", func(context.Context, social.Token) (*social.Profile, error) { return nil, errors.New("rate limited") }, "rate limited"},
		{"no ID", func(context.Context, social.Token) (*social.Profile, error) {
			return &social.Profile{Email: "taylor@laravel.com"}, nil
		}, "has no ID"},
		{"no profile", func(context.Context, social.Token) (*social.Profile, error) { return nil, nil }, "has no ID"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newOAuthServer(t)
			client := withProviders(t, map[social.Provider]social.Driver{
				"discord": social.OAuth2{
					AuthorizeURL: server.URL + "/oauth/authorize",
					TokenURL:     server.URL + "/oauth/token",
					ClientID:     "gitlab-client",
					ClientSecret: "gitlab-secret",
					User:         test.user,
				},
			})

			_, res := server.logInAt(t, client, "discord")
			reported := res.AssertStatus(http.StatusBadGateway).Reported
			if len(reported) != 1 || !strings.Contains(reported[0].Error(), test.reason) {
				t.Errorf("reported %v, want an error that says %q", reported, test.reason)
			}
		})
	}
}

func TestUserInfoReadsTheStandardClaims(t *testing.T) {
	server := newOAuthServer(t)
	server.profile = map[string]any{"sub": "u-1", "name": "Taylor Otwell", "preferred_username": "taylor", "email": "taylor@laravel.com", "email_verified": "true"}
	client := withProviders(t, map[social.Provider]social.Driver{
		"mock": social.OAuth2{
			AuthorizeURL: server.URL + "/oauth/authorize",
			TokenURL:     server.URL + "/oauth/token",
			ClientID:     "gitlab-client",
			ClientSecret: "gitlab-secret",
			User:         social.UserInfo(server.URL + "/oauth/userinfo"),
		},
	})

	_, res := server.logInAt(t, client, "mock")
	profile := profileOf(t, res)
	if profile.ID != "u-1" || profile.Name != "Taylor Otwell" || profile.Nickname != "taylor" || profile.VerifiedEmail() != "taylor@laravel.com" || profile.Raw["sub"] != "u-1" {
		t.Errorf("the profile is %+v", profile)
	}
	if server.bearer != "Bearer access-123" {
		t.Errorf("the user info request sent Authorization %q", server.bearer)
	}

	server.profile = map[string]any{"name": "No Subject"}
	_, res = server.logInAt(t, client, "mock")
	if reported := res.AssertStatus(http.StatusBadGateway).Reported; len(reported) != 1 || !strings.Contains(reported[0].Error(), "no sub") {
		t.Errorf("reported %v", reported)
	}
}

func TestGitHubEnterpriseLogsUsersInThroughItsServer(t *testing.T) {
	server := newOAuthServer(t)
	server.profile = map[string]any{"id": 7, "login": "taylor", "name": "Taylor Otwell"}
	cfg := laraveltest.Config()
	cfg.Social.GitHub = &config.OAuthClient{ClientID: "gitlab-client", ClientSecret: "gitlab-secret"}
	cfg.Social.GitHubURL = server.URL
	client := laraveltest.New(t, laravel.Options{Config: cfg, Routes: laravel.Routes{Web: routes}})

	authorize, res := server.logInAt(t, client, "github")
	if authorize.Host != strings.TrimPrefix(server.URL, "http://") || authorize.Path != "/login/oauth/authorize" {
		t.Errorf("the authorization URL is %s", authorize)
	}
	profile := profileOf(t, res)
	if profile.ID != "7" || profile.Nickname != "taylor" || profile.VerifiedEmail() != "taylor@laravel.com" {
		t.Errorf("the profile is %+v", profile)
	}
}

func TestOnlyRegisteredProvidersAreFound(t *testing.T) {
	client := withProviders(t, map[social.Provider]social.Driver{
		"gitlab": social.OpenID{Issuer: "https://gitlab.example.com"},
	})

	client.Get("/auth/gitlab/redirect").AssertNotFound()
	client.Get("/auth/gitlab/callback").AssertNotFound()
	client.Get("/auth/okta/redirect").AssertNotFound()

	gitlab := client.FakeSocial("gitlab", &social.Profile{ID: "4242"})
	gitlab.Get("/auth/gitlab/redirect").AssertRedirect("https://social.fake/gitlab/authorize")
	if profile := profileOf(t, gitlab.Get("/auth/gitlab/callback")); profile.Provider != "gitlab" || profile.ID != "4242" {
		t.Errorf("the profile is %+v", profile)
	}
	client.FakeSocial("okta", &social.Profile{ID: "1"}).Get("/auth/okta/callback").AssertNotFound()
}

// socialPackage is a package that adds a social provider.
type socialPackage struct {
	name   social.Provider
	driver social.Driver
}

func (p socialPackage) Register(app *laravel.Registrar) error {
	app.SocialProvider(p.name, p.driver)

	return nil
}

func TestPackagesAddProvidersThatTheApplicationMayReplace(t *testing.T) {
	server := newOAuthServer(t)
	server.discovery = server.openID()
	server.basic = true
	server.claims = map[string]any{"iss": server.URL, "aud": "gitlab-client", "sub": "4242"}
	gitlab := social.OpenID{Issuer: server.URL, ClientID: "gitlab-client", ClientSecret: "gitlab-secret"}
	unused := social.OpenID{Issuer: "https://unused.example", ClientID: "unused"}

	client := laraveltest.New(t, laravel.Options{
		Config: laraveltest.Config(), Routes: laravel.Routes{Web: routes},
		Packages: []laravel.Package{socialPackage{"gitlab", gitlab}, socialPackage{"okta", unused}},
		SocialProviders: map[social.Provider]social.Driver{
			"okta": gitlab,
		},
	})

	for _, provider := range []string{"gitlab", "okta"} {
		_, res := server.logInAt(t, client, provider)
		if profile := profileOf(t, res); profile.Provider != social.Provider(provider) || profile.ID != "4242" {
			t.Errorf("the %s profile is %+v", provider, profile)
		}
	}
}

func TestPackagesCantTakeLaravelsOrAnotherPackagesProvider(t *testing.T) {
	driver := social.OpenID{Issuer: "https://gitlab.com"}
	tests := []struct {
		name     string
		packages []laravel.Package
		want     string
	}{
		{"Laravel's", []laravel.Package{socialPackage{"github", driver}}, `the social provider name "github" is Laravel's`},
		{"another package's", []laravel.Package{socialPackage{"gitlab", driver}, socialPackage{"gitlab", driver}}, "the social provider gitlab is already taken by another package"},
		{"a nil driver", []laravel.Package{socialPackage{"gitlab", nil}}, "the social provider gitlab is nil"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{Config: laraveltest.Config(), Packages: test.packages})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("New returned %v, want an error that says %q", err, test.want)
			}
		})
	}
}
