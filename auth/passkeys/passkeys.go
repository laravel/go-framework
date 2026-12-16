// Package passkeys lets users register passkeys and log in with them, using
// WebAuthn.
//
// Install the package in bootstrap/app.go, and list [CreateTable] in your
// migrations:
//
//	Packages: []laravel.Package{passkeys.New()},
//
// Each ceremony takes two requests. The first returns options for the
// browser's navigator.credentials API and keeps a one-time challenge in the
// session, and the second verifies the browser's response against it:
//
//	route.Get("/passkeys/login/options", func(r *web.Request) *web.Response {
//		return passkeys.LoginOptions(r)
//	})
//	route.Post("/passkeys/login", func(r *web.Request) *web.Response {
//		user, err := passkeys.Login[models.User](r)
//		if err != nil {
//			return web.Fail(err)
//		}
//		if err := auth.Login(r, user, false); err != nil {
//			return web.Fail(err)
//		}
//
//		return web.JSON(map[string]string{"redirect": "/dashboard"})
//	})
//
// The handler answers with JSON for the page's fetch call to follow, since
// fetch would follow a redirect itself. Login finds the passkey's owner
// through the application's auth.Users, so a user that Users omits, such as
// a suspended one, can't log in. It doesn't log anyone in itself: pass true
// to auth.Login only if the user asked to be remembered.
//
// [RegistrationOptions] and [Register] add a passkey to a user's account,
// [ConfirmOptions] and [Confirm] check that the logged-in user is still
// present before a sensitive action, and [For] and [Delete] manage the
// passkeys a user has. On routes without a session, such as API routes, the
// challenge is kept in the cache instead, and the options carry a
// challenge_id that the client sends back.
//
// Your user type implements [User].
package passkeys

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/validation"
	"go.laravel.com/web"

	"go.laravel.com/internal/webauthn"
)

// User is a user type that can register passkeys and log in with them.
// Implement it on your user model with value receivers, next to
// [auth.Authenticatable]:
//
//	func (u User) PasskeyUserHandle() string  { return u.AuthIdentifier() }
//	func (u User) PasskeyDisplayName() string { return u.Name }
//	func (u User) PasskeyUsername() string    { return u.Email }
type User interface {
	auth.Authenticatable
	// PasskeyUserHandle returns the stable, opaque identifier that the
	// user's authenticators store with their passkeys, at most 64 bytes.
	// Authenticators return it when the user logs in, and [Login] checks it
	// against the user who owns the passkey. Never return personal
	// information, such as an email address, and never change it once the
	// user has passkeys.
	PasskeyUserHandle() string
	// PasskeyDisplayName returns the name the authenticator shows for the
	// account, such as the user's full name.
	PasskeyDisplayName() string
	// PasskeyUsername returns the account identifier the authenticator
	// shows below the display name, such as the user's email address.
	PasskeyUsername() string
}

// Config holds the passkey settings. [New] reads them from the environment.
type Config struct {
	// RelyingPartyID is the domain passkeys belong to, read from
	// PASSKEYS_RP_ID. It defaults to the host of APP_URL. Passkeys work on
	// that domain and its subdomains, and stop working if it changes.
	RelyingPartyID string
	// RelyingPartyName is the name authenticators show for your
	// application, read from PASSKEYS_RP_NAME. It defaults to APP_NAME.
	RelyingPartyName string
	// AllowedOrigins lists the origins that may complete a ceremony, such as
	// https://example.com. It holds APP_URL's origin and the comma-separated
	// origins in PASSKEYS_ALLOWED_ORIGINS.
	AllowedOrigins []string
	// Timeout is how long the user has to complete a ceremony, read in
	// seconds from PASSKEYS_TIMEOUT. It defaults to five minutes, and each
	// challenge expires after it.
	Timeout time.Duration
}

// New returns the passkeys package, for laravel.Options.Packages. Each
// configure function changes the settings that the package read from the
// environment:
//
//	passkeys.New(func(cfg *passkeys.Config) {
//		cfg.AllowedOrigins = append(cfg.AllowedOrigins, "https://admin.example.com")
//	})
func New(configure ...func(cfg *Config)) laravel.Package {
	return &service{configure: configure}
}

type service struct {
	configure []func(cfg *Config)
	config    Config
}

// Register reads the package's settings and checks them, so an application
// with a relying party ID its origins can't use does not start.
func (s *service) Register(app *laravel.Registrar) error {
	env, appConfig := app.Env(), app.Config().App
	base, err := url.Parse(appConfig.URL)
	if err != nil {
		return fmt.Errorf("passkeys: APP_URL %q is not a URL: %w", appConfig.URL, err)
	}
	cfg := Config{
		RelyingPartyID:   env.String("PASSKEYS_RP_ID", base.Hostname()),
		RelyingPartyName: env.String("PASSKEYS_RP_NAME", appConfig.Name),
		AllowedOrigins:   slices.Concat([]string{base.Scheme + "://" + base.Host}, env.List("PASSKEYS_ALLOWED_ORIGINS")),
		Timeout:          time.Duration(env.Int("PASSKEYS_TIMEOUT", 300)) * time.Second,
	}
	for _, change := range s.configure {
		change(&cfg)
	}
	cfg.normalize()
	cfg.RelyingPartyName = cmp.Or(cfg.RelyingPartyName, cfg.RelyingPartyID)
	if err := cfg.check(); err != nil {
		return err
	}
	s.config = cfg
	app.Services(s)

	return nil
}

// normalize lowercases the relying party ID, and writes each web origin as
// browsers report it in client data: a lowercase scheme and host, without the
// scheme's default port or a trailing slash. Otherwise an APP_URL such as
// http://localhost:80 or http://LOCALHOST would pass check, and then no
// ceremony would match its origin.
func (c *Config) normalize() {
	c.RelyingPartyID = strings.ToLower(c.RelyingPartyID)
	for i, origin := range c.AllowedOrigins {
		c.AllowedOrigins[i] = normalizeOrigin(origin)
	}
}

// normalizeOrigin returns an http or https origin as browsers serialize it.
// It returns other origins, and those with more than a scheme and host, as
// they are, for check to judge.
func normalizeOrigin(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" ||
		parsed.User != nil || parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return origin
	}
	host, port := strings.ToLower(parsed.Hostname()), parsed.Port()
	if port == "" || parsed.Scheme == "http" && port == "80" || parsed.Scheme == "https" && port == "443" {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}

		return parsed.Scheme + "://" + host
	}

	return parsed.Scheme + "://" + net.JoinHostPort(host, port)
}

// check reports a relying party ID that isn't a domain, a timeout that isn't
// positive, and an allowed web origin whose host is outside the relying
// party ID, which browsers would refuse (§5.1.3 of WebAuthn Level 3). Origins
// of other schemes, such as android:apk-key-hash:..., belong to native apps
// and are allowed as they are.
func (c Config) check() error {
	if c.RelyingPartyID == "" || net.ParseIP(c.RelyingPartyID) != nil || strings.ContainsAny(c.RelyingPartyID, ":/") {
		return fmt.Errorf("passkeys: the relying party ID %q must be a domain: set PASSKEYS_RP_ID or APP_URL", c.RelyingPartyID)
	}
	if c.Timeout <= 0 {
		return errors.New("passkeys: PASSKEYS_TIMEOUT must be a positive number of seconds")
	}
	if len(c.AllowedOrigins) == 0 {
		return errors.New("passkeys: at least one allowed origin is required")
	}
	for _, origin := range c.AllowedOrigins {
		parsed, err := url.Parse(origin)
		if err != nil {
			return fmt.Errorf("passkeys: the allowed origin %q is not a URL", origin)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			continue
		}
		host := parsed.Hostname()
		if parsed.Path != "" || parsed.RawQuery != "" || origin != parsed.Scheme+"://"+parsed.Host {
			return fmt.Errorf("passkeys: the allowed origin %q must be a scheme and host, such as https://example.com", origin)
		}
		if host != c.RelyingPartyID && !strings.HasSuffix(host, "."+c.RelyingPartyID) {
			return fmt.Errorf("passkeys: the allowed origin %q is outside the relying party ID %q, so browsers would refuse its passkeys", origin, c.RelyingPartyID)
		}
	}

	return nil
}

// configOf returns the installed package's settings.
func configOf(r *web.Request) (cfg Config) {
	defer func() {
		if recover() != nil {
			panic("passkeys: the application didn't install passkeys: add passkeys.New() to laravel.Options.Packages in bootstrap/app.go")
		}
	}()

	return laravel.ServicesOf[*service](r).config
}

// ceremony returns what a ceremony expects, with the challenge it issued.
func (c Config) ceremony(challenge []byte) webauthn.Ceremony {
	return webauthn.Ceremony{
		Challenge:               challenge,
		RPID:                    c.RelyingPartyID,
		Origins:                 c.AllowedOrigins,
		RequireUserVerification: true,
	}
}

var (
	// ErrInvalid is the validation error returned when the browser's
	// response fails verification, such as a wrong signature or origin, or
	// an authenticator that didn't verify the user. Passed to [web.Fail], it
	// responds like a failed validation on the credential field: a 422 for
	// JSON requests, or a redirect back with the error flashed. The
	// returned error wraps ErrInvalid and its Error method says why, for
	// your logs.
	ErrInvalid error = invalid("This passkey couldn't be verified. Please try again.")
	// ErrExpired is the validation error returned when the response doesn't
	// match a pending ceremony: none is pending, or the challenge expired,
	// was already used, or was issued to another user. A response to a
	// challenge that another session or client holds fails with ErrInvalid
	// instead, since its challenge doesn't match this session's.
	ErrExpired error = invalid("This passkey request expired. Please try again.")
	// ErrUnknown is the validation error returned when no account has the
	// passkey, when the application's auth.Users doesn't return its owner,
	// or when the passkey belongs to someone other than the user confirming.
	ErrUnknown error = invalid("This passkey isn't registered. It may have been removed from your account.")
	// ErrNotFound is the HTTP 404 error [Delete] returns when the user has no
	// passkey with the given ID.
	ErrNotFound error = &web.Error{Status: http.StatusNotFound}
)

func invalid(message string) *web.InputError {
	return &web.InputError{Fields: validation.Errors{{Field: "credential", Messages: []string{message}}}}
}

// rejected wraps a validation error with the reason for logs. web.Fail
// renders only the validation error's message. The validation error is the
// first error the result unwraps to, so its 422 status wins over any status
// the reason carries, such as a 400 for a malformed body.
func rejected(err error, reason error) error {
	return fmt.Errorf("passkeys: %[2]w: %[1]w", err, reason)
}
