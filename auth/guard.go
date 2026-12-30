package auth

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
	"go.laravel.com/lang"
	"go.laravel.com/rate"
	"go.laravel.com/session"
	"go.laravel.com/str"
	"go.laravel.com/validation"
	"go.laravel.com/web"
)

const (
	// rememberCookie holds a remembered user's ID, remember token, password
	// fingerprint, and expiry.
	rememberCookie = "remember_web"
	// defaultRememberLifetime is how long a remember cookie lasts when
	// [Session.RememberFor] is not set: 400 days, the longest browsers allow.
	defaultRememberLifetime = 400 * 24 * time.Hour
	// fingerprintKey is the session key of the logged-in user's password
	// fingerprint, next to [session.UserIDKey].
	fingerprintKey   = "_auth.web.fingerprint"
	failed           = "These credentials do not match our records."
	incorrectPassMsg = "The provided password is incorrect."
)

var defaultLoginLimit = rate.PerMinute(5)

// ErrInvalidCredentials is the cause of the [*web.InputError] returned by
// [Validate], [Attempt], and [AttemptThrottled] when the login or password is wrong.
var ErrInvalidCredentials = errors.New("auth: invalid credentials")

// Session is a middleware that authenticates users through the HTTP session.
// Append it to the web middleware group after StartSession, parameterized by
// your user type:
//
//	Middleware: func(m *laravel.Middleware, cfg *config.Config) {
//		m.Web.Append(auth.Session[models.User]{})
//	},
//
// Session resolves users through the [Users] provider registered for U in
// laravel.Options.Users, falling back to [ModelUsers] when none is registered.
//
// The session stores both the user's ID and a signed fingerprint of their
// password hash, so changing a password invalidates all other sessions. When a
// user logs in with remember enabled, Session also issues an encrypted cookie
// that lasts 400 days by default (or [Session.RememberFor]) and restores their
// session after it expires.
//
// Session loads the authenticated user before the handler runs so subsequent
// reads with [User] or r.User cannot fail. Any database error during loading
// fails the request immediately.
type Session[U Authenticatable] struct {
	// Username is the login identifier field used for [Attempt] and [Validate]
	// errors and as the default [ModelUsers] lookup column. An empty
	// string defaults to "email".
	Username string

	// RememberFor is how long the remember cookie lasts when a user logs in
	// with remember enabled. A non-positive duration defaults to 400 days, the
	// longest lifetime browsers allow; positive durations shorter than one
	// second round up to one second.
	RememberFor time.Duration
}

func (Session[U]) sessionGuard() {}

// LoginField returns the user type and login field Laravel uses on routes
// without the session middleware.
func (m Session[U]) LoginField() (reflect.Type, string) {
	return reflect.TypeFor[U](), cmp.Or(m.Username, "email")
}

// Handle loads the session user or remember cookie, attaches the auth guard to
// r, invokes next, and queues any remember-cookie update on the response.
func (m Session[U]) Handle(r *web.Request, next web.Next) *web.Response {
	if !r.HasSession() {
		return web.Fail(fmt.Errorf("auth: Session[%s] needs a session: append it to the web middleware group, after StartSession", typeName[U]()))
	}
	_, username := m.LoginField()
	accounts, err := newAccounts[U](r, username)
	if err != nil {
		return web.Fail(err)
	}
	rememberFor := m.RememberFor
	switch {
	case rememberFor <= 0:
		rememberFor = defaultRememberLifetime
	case rememberFor < time.Second:
		rememberFor = time.Second
	}
	g := &guard[U]{accounts: accounts, rememberFor: rememberFor, session: r.Session()}
	if r.Value(authguard.StatefulAPI{}) == true {
		g.tokenRoute = true
		if scopes, ok := r.Value(routeScopesKey{}).([]string); ok {
			g.routeScopes = scopes
		}
	}
	if sent, err := r.Cookie(rememberCookie); err == nil {
		var parsed remembered
		if json.Unmarshal([]byte(sent.Value), &parsed) == nil {
			g.sent = &parsed
		}
	}
	ctx := authguard.With(r.Context(), g)
	ctx = context.WithValue(ctx, sessionKey{}, g)
	if test, acting := actingAs[U](r.Context()); acting {
		g.acting = true
		g.user = test.currentUser()
		_, g.testScopes = test.credential()
	} else if err := g.load(ctx); err != nil {
		return web.Fail(err)
	}

	res := next(r.WithContext(ctx))

	if c := g.queuedCookie(); c != nil {
		res.WithCookie(c)
	}

	return res
}

type sessionKey struct{}

func sessionGuard[U Authenticatable](ctx context.Context) (*guard[U], error) {
	raw := ctx.Value(sessionKey{})
	if raw == nil {
		return nil, fmt.Errorf("auth: Via[%s].OrSession() needs a session guard: move the route to the web group, add auth.Session[%[1]s]{} after StartSession, or remove .OrSession() on stateless routes", typeName[U]())
	}
	g, ok := raw.(*guard[U])
	if !ok {
		other := raw.(current).userType()

		return nil, fmt.Errorf("auth: Via[%s].OrSession() needs auth.Session[%[1]s]{}, but this route's session guard logs in %s", typeName[U](), other)
	}

	return g, nil
}

// Attempt verifies login (such as an email address) and password, logs the
// user into the session, and optionally issues a remember cookie when remember
// is true:
//
//	if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
//		return web.Fail(err)
//	}
//
//	return auth.RedirectIntended("/dashboard")
//
// Attempt limits password checks to five attempts per minute for each login
// and [web.Request.IPNetwork], ignoring case, accents, and surrounding
// whitespace, and clears the count when the password matches. Use
// [AttemptThrottled] to change that limit.
//
// If credentials do not match, Attempt returns a [*web.InputError] with "These
// credentials do not match our records." attached to [Session.Username]
// ("email" by default), so browsers redirect back to the login form. Checking a
// wrong password takes the same time as an unknown identifier.
//
// When the matched user has confirmed two-factor authentication, Attempt
// starts a pending challenge in the session and returns [ErrTwoFactorRequired]
// without signing them in. On success without two-factor authentication,
// Attempt regenerates the session ID and upgrades the stored password hash if
// its algorithm or cost parameters differ from the configured hashing settings. Attempt returns an error
// on routes without [Session], and panics if r has no authentication guard.
func Attempt(r *web.Request, login, password string, remember bool) error {
	return AttemptThrottled(r, login, password, remember, defaultLoginLimit)
}

// AttemptThrottled signs the user in like [Attempt], overriding the default
// five-attempts-per-minute limit for each login and [web.Request.IPNetwork].
// Different limits count attempts separately.
//
//	err := auth.AttemptThrottled(
//		r,
//		form.Email,
//		form.Password,
//		form.Remember,
//		rate.PerMinute(3),
//	)
//	if err != nil {
//		return web.Fail(err)
//	}
//
// An exhausted limit redirects browser requests back with a field error on
// [Session.Username] and responds with HTTP 429 JSON for API clients before
// checking the password. Matching credentials clear the limit. Cache errors
// are returned to the caller, including errors clearing the limit after login.
func AttemptThrottled(r *web.Request, login, password string, remember bool, limit rate.Limit) error {
	throttle := &loginThrottle{ip: r.IP(), network: r.IPNetwork(), limit: limit}

	return currentOf(r.Context()).attempt(r.Context(), login, password, remember, throttle)
}

type loginThrottle struct {
	ip      string
	network string
	limit   rate.Limit
}

// Validate verifies login and password and returns the matching user without
// starting a session or two-factor challenge. If the credentials do not match,
// it returns a [*web.InputError] wrapping [ErrInvalidCredentials] on the same
// field as [Attempt]. Pair Validate with [LoginWithTwoFactor] for custom web
// sign-in flows, or with [VerifyTwoFactor] and [CreateToken] for mobile APIs.
//
// Validate enforces the same five-attempts-per-minute rate limit as [Attempt],
// upgrades outdated password hashes, and works on both session and stateless
// routes using the application's configured [Users] provider.
func Validate[U Authenticatable](r *web.Request, login, password string) (*U, error) {
	a := loginAccounts[U](r)
	key, err := limitLogin(r.Context(), login, r.IP(), r.IPNetwork(), a.username, defaultLoginLimit)
	if err != nil {
		return nil, err
	}

	user, valid, err := a.validate(r.Context(), login, password)
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, invalidCredentialsError(r, a.username)
	}
	if err := rate.Clear(r.Context(), key); err != nil {
		return nil, err
	}

	return user, nil
}

// Login authenticates an existing user into the session immediately without
// checking a password or two-factor code, such as right after registration or
// social login. When remember is true, Login also issues a remember cookie.
// To require a two-factor challenge for enrolled users, use
// [LoginWithTwoFactor]. It returns an error on routes without [Session], and
// panics if r has no authentication guard for type U.
func Login[U Authenticatable](r *web.Request, user *U, remember bool) error {
	return guardOf[U](r.Context()).login(r.Context(), user, remember, false)
}

// LoginWithTwoFactor authenticates an existing user into the session like
// [Login], except that users who have confirmed two-factor authentication
// receive [ErrTwoFactorRequired] and must complete a challenge before signing
// in. Use it in custom login flows (such as after [Validate] or
// [ResetPassword]) where enrolled users should still enter a code.
func LoginWithTwoFactor[U Authenticatable](r *web.Request, user *U, remember bool) error {
	return guardOf[U](r.Context()).login(r.Context(), user, remember, true)
}

// Logout signs the current user out, rotates their remember token to
// invalidate remember cookies on all devices, clears the remember cookie on
// the response, and invalidates the session (regenerating its ID and CSRF
// token). To keep the user logged in on their other devices, use
// [LogoutCurrentDevice]. It returns an error on routes without [Session], and
// panics if r has no authentication guard.
func Logout(r *web.Request) error {
	return currentOf(r.Context()).logout(r.Context())
}

// LogoutCurrentDevice signs the current user out of the current device only.
// Like [Logout], it clears the remember cookie on the response and invalidates
// the session (regenerating its ID and CSRF token), but it keeps the user's
// remember token so their remember cookies on other devices keep working. It
// returns an error on routes without [Session], and panics if r has no
// authentication guard.
func LogoutCurrentDevice(r *web.Request) error {
	return currentOf(r.Context()).logoutCurrentDevice(r.Context())
}

// CheckPassword reports whether password matches the authenticated user's
// stored bcrypt hash. It returns false for guests and panics if r has no
// authentication guard.
func CheckPassword(r *web.Request, password string) bool {
	return currentOf(r.Context()).checkPassword(password)
}

// ConfirmPassword verifies that password matches the authenticated user's
// current password and records the confirmation timestamp in the session for
// routes protected by [RequirePassword]. It returns [ErrUnauthenticated] for a
// guest, a [*web.InputError] on "password" when the password is incorrect, an
// error on routes without [Session], and panics if r has no authentication
// guard.
func ConfirmPassword(r *web.Request, password string) error {
	return currentOf(r.Context()).confirmPassword(r.Context(), password)
}

// LogoutOtherDevices verifies that password matches the authenticated user's
// current password, rehashes and stores it so other browser sessions and
// remember cookies stop working, and keeps the current session signed in.
// Personal access tokens stay valid. It dispatches [OtherDevicesLoggedOut]
// without dispatching [PasswordUpdated]. It returns [ErrUnauthenticated] for a
// guest, a [*web.InputError] on "password" when the password is incorrect, an
// error on routes without [Session], and panics if r has no authentication
// guard.
func LogoutOtherDevices(r *web.Request, password string) error {
	return currentOf(r.Context()).logoutOtherDevices(r.Context(), password)
}

// UpdatePassword hashes password and stores it for the authenticated user,
// even if it matches their current password. The new hash invalidates all
// sessions and remember cookies except the current session and its cookie.
// When called from a session, stores that track sessions by user ID also
// delete the user's other sessions immediately. Personal access tokens stay
// valid. UpdatePassword dispatches both [OtherDevicesLoggedOut] and
// [PasswordUpdated]. UpdatePassword requires a session or a personal access
// token and panics if r has no authentication guard.
func UpdatePassword(r *web.Request, password string) error {
	return currentOf(r.Context()).updatePassword(r.Context(), password)
}

// accounts finds and updates users of type U, and signs and hashes for
// them.
type accounts[U Authenticatable] struct {
	users    Users[U]
	username string
	// signer signs password fingerprints and reset tokens.
	signer signer
	hasher hash.Hasher
}

func loginAccounts[U Authenticatable](r *web.Request) accounts[U] {
	if g, ok := authguard.Find(r).(*guard[U]); ok && g.users != nil {
		return g.accounts
	}

	return newLoginAccounts[U](r, "")
}

func newLoginAccounts[U Authenticatable](ctx context.Context, username string) accounts[U] {
	var provider any
	var field string
	if app, ok := scope.Find[interface {
		Users(user reflect.Type) (any, string)
	}](ctx); ok {
		provider, field = app.Users(reflect.TypeFor[U]())
	}

	username = cmp.Or(username, field, "email")
	if provider == nil {
		provider = ModelUsers[U]{Username: username}
	}

	return accounts[U]{users: provider.(Users[U]), username: username, hasher: hash.From(ctx)}
}

// accountsOf returns the accounts that password resets and email
// verification use: those of the request's auth.Session, or else the
// application's Users with its keys and hasher, on routes that auth.Via
// authenticates or that have no authentication.
func accountsOf[U Authenticatable](r *web.Request) (accounts[U], error) {
	if g, ok := authguard.Find(r).(*guard[U]); ok && g.session != nil {
		return g.accounts, nil
	}

	return newAccounts[U](r, "email")
}

func newAccounts[U Authenticatable](r *web.Request, username string) (accounts[U], error) {
	encrypter, err := crypt.From(r)
	if err != nil {
		return accounts[U]{}, err
	}

	a := newLoginAccounts[U](r, username)
	a.signer = encrypter.Keys()

	return a, nil
}

// validate keeps the matching account for LoginFailed even when the password
// is wrong. Only a valid result may be used to log in.
func (a accounts[U]) validate(ctx context.Context, login, password string) (*U, bool, error) {
	user, err := Found(a.users.FindForLogin(ctx, login))
	if err != nil {
		return nil, false, err
	}
	hashed := ""
	if user != nil {
		hashed = (*user).AuthPassword()
	}
	if !a.hasher.CheckLogin(password, hashed) {
		return user, false, nil
	}

	if a.hasher.NeedsRehash(hashed) && a.hasher.CanHash(password) {
		rehashed, err := a.hasher.Make(password)
		if err != nil {
			return nil, false, err
		}
		if err := a.users.UpdatePassword(ctx, user, rehashed); err != nil {
			return nil, false, err
		}

		user, err = Found(a.users.Find(ctx, (*user).AuthIdentifier()))
		if err != nil || user == nil {
			return nil, false, err
		}
	}

	hooks.DispatchReported(ctx, CredentialsValidated[U]{User: *user})

	return user, true, nil
}

// remembered is the remember cookie's value. The browser decides how long it
// keeps the cookie, so the payload carries its expiry.
type remembered struct {
	ID          string `json:"id"`
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint"`
	Expires     int64  `json:"expires"`
}

// guard is one request's authentication for users of type U.
type guard[U Authenticatable] struct {
	// accounts is the zero value on a guard that auth.Via or WithUser made.
	accounts[U]
	rememberFor time.Duration
	// session is nil when a request guard authenticated the user on a
	// route without a session.
	session *session.Session
	// sent is the remember cookie the browser sent, or nil.
	sent *remembered
	// acting reports whether WithUser logged the user in, rather than the
	// session or a request guard.
	acting       bool
	tokenRoute   bool
	invalidToken bool
	routeScopes  []string

	mu          sync.Mutex
	user        *U
	accessToken *PersonalAccessToken
	testScopes  []string
	remembered  bool
	// token is the remember token this request's cookie holds, or "".
	token string
	// queued is the remember cookie this request sets or forgets, or nil.
	queued *http.Cookie
}

func (g *guard[U]) currentUser() *U {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.user == nil {
		return nil
	}

	return new(*g.user)
}

// load finds the user whose ID the session holds, or else the one the
// remember cookie names.
func (g *guard[U]) load(ctx context.Context) error {
	if id, ok := g.session.Value[string](session.UserIDKey); ok {
		fingerprint, _ := g.session.Value[string](fingerprintKey)
		user, err := Found(g.users.Find(ctx, id))
		if err != nil {
			return err
		}
		if user != nil && g.fingerprintMatches(user, fingerprint) {
			g.set(user)
			hooks.DispatchReported(ctx, UserAuthenticated[U]{User: *user})

			return nil
		}

		// The user is gone, or their password changed since this session
		// logged in.
		g.session.Invalidate()
		g.forgetRememberCookie()
		if user != nil {
			hooks.DispatchReported(ctx, CurrentDeviceLoggedOut[U]{User: *user})
		}

		return nil
	}

	if g.sent == nil {
		return nil
	}
	if g.sent.Expires <= scope.Now(ctx).Unix() {
		g.forgetRememberCookie()

		return nil
	}
	user, err := Found(g.users.Find(ctx, g.sent.ID))
	if err != nil {
		return err
	}
	if user == nil || !g.rememberedBy(user, g.sent) {
		g.forgetRememberCookie()

		return nil
	}

	g.startSession(user)
	g.mu.Lock()
	g.user = user
	g.token = g.sent.Token
	g.remembered = true
	g.mu.Unlock()

	hooks.DispatchReported(ctx, LoggedIn[U]{User: *user, Remember: true})

	return nil
}

func (g *guard[U]) rememberedBy(user *U, sent *remembered) bool {
	token := (*user).AuthRememberToken()
	matches := token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(sent.Token)) == 1

	return matches && g.fingerprintMatches(user, sent.Fingerprint)
}

// User returns a copy of the logged-in user, as a *U, for Request.User. The
// Session middleware loaded it before the handler ran.
func (g *guard[U]) User() any {
	return g.currentUser()
}

func (g *guard[U]) set(user *U) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.user = user
}

func (g *guard[U]) userType() string {
	return typeName[U]()
}

func (g *guard[U]) viaRemember() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.remembered
}

func (g *guard[U]) userID() string {
	g.mu.Lock()
	user := g.user
	g.mu.Unlock()

	if user == nil {
		return ""
	}

	return (*user).AuthIdentifier()
}

func limitLogin(ctx context.Context, login, ip, network, field string, limit rate.Limit) (string, error) {
	key := "login:" + limit.String() + ":" + strings.ToLower(str.ASCII(strings.TrimSpace(login))) + "|" + network
	if _, err := rate.Attempt(ctx, key, limit); err != nil {
		if tooMany, ok := errors.AsType[*rate.TooManyAttemptsError](err); ok {
			hooks.DispatchReported(ctx, LoginThrottled{Login: login, IP: ip, RetryAfter: tooMany.RetryAfter})

			seconds := max(int(math.Ceil(tooMany.RetryAfter.Seconds())), 1)
			message := lang.Choice(ctx, seconds, "Too many login attempts. Please try again in :seconds second.", "Too many login attempts. Please try again in :seconds seconds.", "seconds", seconds)

			return "", &web.Error{
				Status:  http.StatusTooManyRequests,
				Message: message,
				Header:  tooMany.Header(),
				Err: &web.InputError{
					Fields: validation.Errors{{Field: field, Messages: []string{message}}},
				},
			}
		}

		return "", err
	}

	return key, nil
}

func (g *guard[U]) attempt(ctx context.Context, login, password string, remember bool, throttle *loginThrottle) error {
	if err := g.requireSession("Attempt"); err != nil {
		return err
	}

	var key string
	if throttle != nil {
		var err error
		key, err = limitLogin(ctx, login, throttle.ip, throttle.network, g.username, throttle.limit)
		if err != nil {
			return err
		}
	}

	hooks.DispatchReported(ctx, AttemptingLogin{Login: login, Remember: remember})
	user, valid, err := g.accounts.validate(ctx, login, password)
	if err != nil {
		return err
	}
	if !valid {
		if user != nil {
			user = new(*user)
		}
		hooks.DispatchReported(ctx, LoginFailed[U]{User: user, Login: login})

		return invalidCredentialsError(ctx, g.username)
	}

	if throttle != nil {
		if err := rate.Clear(ctx, key); err != nil {
			return err
		}
	}

	return g.login(ctx, user, remember, true)
}

func invalidCredentialsError(ctx context.Context, field string) error {
	return &web.InputError{
		Fields: validation.Errors{{Field: field, Messages: []string{lang.Get(ctx, failed)}}},
		Err:    ErrInvalidCredentials,
	}
}

func (g *guard[U]) login(ctx context.Context, user *U, remember, withTwoFactor bool) error {
	if err := g.requireSession("Login"); err != nil {
		return err
	}

	g.session.Forget(passwordConfirmedAtKey)
	g.session.Forget(twoFactorSetupKey)
	g.session.Forget(twoFactorChallengeKey)

	if withTwoFactor && userHasTwoFactor(user) {
		return g.beginChallenge(ctx, user, remember)
	}

	return g.completeLogin(ctx, user, remember)
}

func (g *guard[U]) completeLogin(ctx context.Context, user *U, remember bool) error {
	if remember {
		token := (*user).AuthRememberToken()
		if token == "" {
			token = newToken()
			if err := g.users.UpdateRememberToken(ctx, user, token); err != nil {
				return err
			}
		}
		g.queueRememberCookie(ctx, user, token)
	}

	g.startSession(user)
	copied := *user
	g.mu.Lock()
	g.user = &copied
	g.testScopes = nil
	g.remembered = false
	g.mu.Unlock()

	hooks.DispatchReported(ctx, LoggedIn[U]{User: copied, Remember: remember})
	hooks.DispatchReported(ctx, UserAuthenticated[U]{User: copied})

	return nil
}

func (g *guard[U]) logout(ctx context.Context) error {
	if err := g.requireSession("Logout"); err != nil {
		return err
	}
	// A new remember token logs out the user's remember cookies on every
	// device while keeping any two-factor disablement generation prefix.
	user := g.currentUser()
	if user != nil {
		token, err := rotateRememberToken(user)
		if err != nil {
			return err
		}
		if err := g.users.UpdateRememberToken(ctx, user, token); err != nil {
			return err
		}
	}
	g.clearSession()
	if user != nil {
		hooks.DispatchReported(ctx, LoggedOut[U]{User: *user})
	}

	return nil
}

func (g *guard[U]) logoutCurrentDevice(ctx context.Context) error {
	if err := g.requireSession("LogoutCurrentDevice"); err != nil {
		return err
	}
	user := g.currentUser()
	g.clearSession()
	if user != nil {
		hooks.DispatchReported(ctx, CurrentDeviceLoggedOut[U]{User: *user})
	}

	return nil
}

func (g *guard[U]) clearSession() {
	g.forgetRememberCookie()
	g.session.Invalidate()

	g.mu.Lock()
	g.user, g.token = nil, ""
	g.testScopes = nil
	g.remembered = false
	g.mu.Unlock()
}

func (g *guard[U]) checkPassword(password string) bool {
	user := g.currentUser()

	return user != nil && hash.Check(password, (*user).AuthPassword())
}

func (g *guard[U]) verifyPassword(ctx context.Context, password string) error {
	if g.currentUser() == nil {
		return ErrUnauthenticated
	}
	if !g.checkPassword(password) {
		return &web.InputError{Fields: validation.Errors{{Field: "password", Messages: []string{lang.Get(ctx, incorrectPassMsg)}}}}
	}

	return nil
}

func (g *guard[U]) confirmPassword(ctx context.Context, password string) error {
	if err := g.requireSession("ConfirmPassword"); err != nil {
		return err
	}
	if err := g.verifyPassword(ctx, password); err != nil {
		return err
	}
	g.session.Put(passwordConfirmedAtKey, scope.Now(ctx).UTC())

	return nil
}

func (g *guard[U]) logoutOtherDevices(ctx context.Context, password string) error {
	if err := g.requireSession("LogoutOtherDevices"); err != nil {
		return err
	}
	if err := g.verifyPassword(ctx, password); err != nil {
		return err
	}
	_, err := g.replacePassword(ctx, password)

	return err
}

func (g *guard[U]) updatePassword(ctx context.Context, password string) error {
	fresh, err := g.replacePassword(ctx, password)
	if err != nil {
		return err
	}
	if fresh != nil {
		hooks.DispatchReported(ctx, PasswordUpdated[U]{User: *fresh})
	}

	return nil
}

func (g *guard[U]) replacePassword(ctx context.Context, password string) (*U, error) {
	if token, _ := g.credential(); g.session == nil && token == nil {
		return nil, g.requireSession("UpdatePassword")
	}
	user := g.currentUser()
	if user == nil {
		return nil, ErrUnauthenticated
	}
	hashed, err := g.hasher.Make(password)
	if err != nil {
		return nil, err
	}
	if err := g.users.UpdatePassword(ctx, user, hashed); err != nil {
		return nil, err
	}

	fresh, err := Found(g.users.Find(db.Writer(ctx), (*user).AuthIdentifier()))
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		if g.session != nil {
			return nil, g.logout(ctx)
		}
		g.mu.Lock()
		g.user, g.accessToken = nil, nil
		g.mu.Unlock()

		return nil, nil
	}

	if g.session != nil {
		// The new fingerprint keeps this session logged in and ends the others.
		g.startSession(fresh)
		g.session.DestroyOtherSessions((*fresh).AuthIdentifier())
		if token := g.rememberToken(ctx, fresh); token != "" {
			g.queueRememberCookie(ctx, fresh, token)
		}
	}
	g.set(fresh)
	hooks.DispatchReported(ctx, OtherDevicesLoggedOut[U]{User: *fresh})

	return fresh, nil
}

func (g *guard[U]) emailVerified() (verified, loggedIn bool) {
	user := g.currentUser()
	if user == nil {
		return false, false
	}

	verifiable, ok := any(*user).(MustVerifyEmail)
	if !ok {
		panic(fmt.Sprintf("auth: RequireVerifiedEmail reads whether %s verified their email, but %[1]s doesn't implement auth.MustVerifyEmail: add HasVerifiedEmail and EmailForVerification methods with value receivers", typeName[U]()))
	}

	return verifiable.HasVerifiedEmail(), true
}

// startSession gives the session a new ID, so one an attacker planted stops
// working, and stores the user in it.
func (g *guard[U]) startSession(user *U) {
	g.session.Regenerate()
	g.session.Put(session.UserIDKey, (*user).AuthIdentifier())
	g.session.Put(fingerprintKey, g.fingerprint(user))
}

// rememberToken returns the remember token this request's cookie holds for
// the user, or "".
func (g *guard[U]) rememberToken(ctx context.Context, user *U) string {
	g.mu.Lock()
	token := g.token
	g.mu.Unlock()
	if token != "" {
		return token
	}

	if g.sent != nil &&
		g.sent.Expires > scope.Now(ctx).Unix() &&
		g.sent.ID == (*user).AuthIdentifier() &&
		g.sent.Token == (*user).AuthRememberToken() {
		return g.sent.Token
	}

	return ""
}

func (g *guard[U]) queueRememberCookie(ctx context.Context, user *U, token string) {
	value, _ := json.Marshal(remembered{
		ID:          (*user).AuthIdentifier(),
		Token:       token,
		Fingerprint: g.fingerprint(user),
		Expires:     scope.Now(ctx).Add(g.rememberFor).Unix(),
	})

	g.mu.Lock()
	defer g.mu.Unlock()

	g.token = token
	g.queued = cookie.New(rememberCookie, string(value), g.rememberFor)
}

func (g *guard[U]) forgetRememberCookie() {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.sent != nil || g.token != "" {
		g.queued = cookie.Forget(rememberCookie)
	}
}

func (g *guard[U]) queuedCookie() *http.Cookie {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.queued
}

func (g *guard[U]) requireSession(operation string) error {
	if g.session != nil {
		return nil
	}

	return fmt.Errorf("auth: %s needs a session, but this request uses a request guard or auth.WithUser instead of auth.Session", operation)
}

// fingerprint signs the user's password hash and two-factor identity, so a
// session or remember cookie stops working when the password changes or when
// two-factor authentication is enabled or disabled, while remaining stable
// when codes are consumed or recovery codes are regenerated.
func (g *guard[U]) fingerprint(user *U) string {
	return g.signer.signParts([]byte((*user).AuthPassword()), twoFactorIdentity(user))
}

func (g *guard[U]) fingerprintMatches(user *U, fingerprint string) bool {
	return g.signer.verifyParts(fingerprint, []byte((*user).AuthPassword()), twoFactorIdentity(user))
}

// A signer holds the application's keys, the current key first. It signs
// with the current key and accepts a signature from any key, so signatures
// keep working after the key rotates.
type signer [][]byte

func (s signer) sign(value string) string {
	return hmacSHA256(s[0], value)
}

func (s signer) verify(value, signature string) bool {
	return slices.ContainsFunc(s, func(key []byte) bool {
		return hmac.Equal([]byte(hmacSHA256(key, value)), []byte(signature))
	})
}

func (s signer) signParts(parts ...[]byte) string {
	return hmacSHA256Parts(s[0], parts...)
}

func (s signer) verifyParts(signature string, parts ...[]byte) bool {
	return slices.ContainsFunc(s, func(key []byte) bool {
		return hmac.Equal([]byte(hmacSHA256Parts(key, parts...)), []byte(signature))
	})
}

func hmacSHA256(key []byte, value string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))

	return hex.EncodeToString(mac.Sum(nil))
}

func hmacSHA256Parts(key []byte, parts ...[]byte) string {
	mac := hmac.New(sha256.New, key)
	var length [4]byte
	for _, part := range parts {
		binary.BigEndian.PutUint32(length[:], uint32(len(part)))
		mac.Write(length[:])
		mac.Write(part)
	}

	return hex.EncodeToString(mac.Sum(nil))
}

func newToken() string {
	return rand.Text() + rand.Text()
}
