package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
	"go.laravel.com/lang"
	"go.laravel.com/rate"
	"go.laravel.com/session"
	"go.laravel.com/urls"
	"go.laravel.com/validation"
	"go.laravel.com/web"
)

const (
	twoFactorSetupKey          = "auth.two_factor_setup"
	twoFactorChallengeKey      = "auth.two_factor_challenge"
	passwordConfirmedAtKey     = "auth.password_confirmed_at"
	twoFactorChallengeLifetime = 10 * time.Minute
	twoFactorChallengeRoute    = "two-factor.challenge"
	passwordConfirmRoute       = "password.confirm"
	invalidCodeMessage         = "The provided two-factor authentication code was invalid."
	expiredLoginMessage        = "Your login has expired. Please log in again."

	// generationLength keeps a stable prefix inside remember_token so
	// disabling two-factor authentication never restores a pre-enrollment
	// fingerprint, while Logout rotates only the suffix.
	generationLength = 20
)

// ErrTwoFactorRequired is returned by [Attempt], [AttemptThrottled], and
// [LoginWithTwoFactor] when an enrolled user must enter a second factor before
// signing in. Requests expecting JSON receive HTTP 200 with
// {"two_factor": true}. Browser requests redirect to the route named
// "two-factor.challenge" when one is registered.
var ErrTwoFactorRequired error = twoFactorRequired{}

type twoFactorRequired struct{}

func (twoFactorRequired) Error() string   { return "Two-factor authentication is required." }
func (twoFactorRequired) StatusCode() int { return http.StatusUnauthorized }

func (twoFactorRequired) Respond(r *web.Request) *web.Response {
	if r.ExpectsJSON() {
		return web.JSON(map[string]bool{"two_factor": true})
	}
	if !urls.Has(r, twoFactorChallengeRoute) {
		return nil
	}

	return web.RedirectRoute(twoFactorChallengeRoute)
}

type pendingChallenge struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Remember    bool   `json:"remember"`
	Expires     int64  `json:"expires"`
}

// HasTwoFactor reports whether user has confirmed two-factor authentication.
// It returns false for a nil user or one who has not finished setup.
func HasTwoFactor[U TwoFactorAuthenticatable](user *U) bool {
	return user != nil && (*user).TwoFactorCredentials() != nil
}

// ChallengedUser returns the user waiting to complete a two-factor login
// challenge in the current session, or nil if no challenge is active, the
// challenge expired after ten minutes, or the user's password or authenticator
// changed. When a stored challenge is no longer valid, it is cleared and
// "Your login has expired. Please log in again." is flashed to "status".
//
// ChallengedUser returns an error on routes without [Session], and panics if
// r has no authentication guard for U.
func ChallengedUser[U TwoFactorAuthenticatable](r *web.Request) (*U, error) {
	user, _, err := guardOf[U](r.Context()).challenged(r.Context())

	return user, err
}

// CompleteTwoFactorChallenge verifies an authenticator or recovery code for
// the pending login challenge and finishes logging the user in, honoring the
// "remember me" choice from the login form.
//
// A missing or expired challenge returns [ErrUnauthenticated] and flashes
// "Your login has expired. Please log in again." to "status". Invalid codes
// and exhausted limits (five attempts per minute per account) return errors on
// the "code" field without flashing the submitted code back to the session.
func CompleteTwoFactorChallenge(r *web.Request, code string) error {
	return currentOf(r.Context()).completeTwoFactorChallenge(r.Context(), code)
}

// VerifyTwoFactor verifies an authenticator or recovery code for user without
// requiring a browser session, such as when issuing a personal access token
// for a mobile app. It enforces the same five-attempts-per-minute per-account
// limit and single-use replay protection as [CompleteTwoFactorChallenge],
// persists the updated credentials through the user provider, and returns the
// updated user.
func VerifyTwoFactor[U TwoFactorAuthenticatable](r *web.Request, user *U, code string) (*U, error) {
	if user == nil {
		return nil, invalidCodeError(r.Context())
	}

	var users Users[U]
	if g, ok := authguard.Find(r.Context()).(*guard[U]); ok && g.users != nil {
		users = g.users
	} else {
		users = usersOf[U](r, "email")
	}

	updater, err := twoFactorUpdaterOf(users)
	if err != nil {
		return nil, err
	}

	return consumeTwoFactorCode(r.Context(), updater, user, code)
}

// EnableTwoFactor starts two-factor setup in the current session. Calling it
// again keeps the same setup key until the user confirms or cancels setup. For
// a user who has already enabled two-factor authentication, EnableTwoFactor
// does nothing.
func EnableTwoFactor(r *web.Request) error {
	return currentOf(r.Context()).enableTwoFactor(r.Context())
}

// PendingTwoFactorSetup returns the setup key and QR code for a pending two-factor
// setup in the current session, or nil if setup has not been started.
func PendingTwoFactorSetup(r *web.Request) (*TwoFactorSetup, error) {
	return currentOf(r.Context()).pendingTwoFactor(r.Context())
}

// ConfirmTwoFactor verifies the first six-digit code from the user's
// authenticator app, saves the encrypted credentials and eight recovery codes,
// clears the pending setup from the session, and logs out the user's other
// devices.
func ConfirmTwoFactor(r *web.Request, code string) error {
	return currentOf(r.Context()).confirmTwoFactor(r.Context(), code)
}

// RegenerateRecoveryCodes replaces all eight recovery codes for the
// authenticated user without changing their authenticator secret or logging
// out other devices. It does nothing if the user has not enabled two-factor
// authentication.
func RegenerateRecoveryCodes(r *web.Request) error {
	return currentOf(r.Context()).regenerateRecoveryCodes(r.Context())
}

// DisableTwoFactor cancels any pending setup and removes confirmed two-factor
// credentials for the authenticated user. When confirmed credentials are
// removed, DisableTwoFactor also rotates the remember token generation and
// logs out the user's other devices.
func DisableTwoFactor(r *web.Request) error {
	return currentOf(r.Context()).disableTwoFactor(r.Context())
}

// CheckPages verifies that applications whose user type implements
// [TwoFactorAuthenticatable] register a route named "two-factor.challenge".
// Laravel calls CheckPages when the application starts.
func (m Session[U]) CheckPages(lookup func(name string) (urls.NamedRoute, bool)) error {
	if !reflect.TypeFor[U]().Implements(reflect.TypeFor[TwoFactorAuthenticatable]()) {
		return nil
	}
	if _, ok := lookup(twoFactorChallengeRoute); ok {
		return nil
	}

	return fmt.Errorf(`auth: %s implements auth.TwoFactorAuthenticatable, so Laravel needs a route named %q to show the two-factor challenge form`, typeName[U](), twoFactorChallengeRoute)
}

func (g *guard[U]) beginChallenge(ctx context.Context, user *U, remember bool) error {
	g.session.Regenerate()
	g.session.Forget(session.UserIDKey)
	g.session.Forget(fingerprintKey)
	g.forgetRememberCookie()
	g.mu.Lock()
	g.user, g.token = nil, ""
	g.remembered = false
	g.mu.Unlock()

	g.session.Put(twoFactorChallengeKey, pendingChallenge{
		ID:          (*user).AuthIdentifier(),
		Fingerprint: g.fingerprint(user),
		Remember:    remember,
		Expires:     scope.Now(ctx).Add(twoFactorChallengeLifetime).Unix(),
	})

	hooks.DispatchReported(ctx, TwoFactorChallenged[U]{User: *user})

	return ErrTwoFactorRequired
}

func (g *guard[U]) challenged(ctx context.Context) (*U, bool, error) {
	if err := g.requireSession("ChallengedUser"); err != nil {
		return nil, false, err
	}
	challenge, ok := g.session.Value[pendingChallenge](twoFactorChallengeKey)
	if !ok || challenge.ID == "" {
		return nil, false, nil
	}
	if scope.Now(ctx).Unix() < challenge.Expires {
		user, err := Found(g.users.Find(ctx, challenge.ID))
		if err != nil {
			return nil, false, err
		}
		if user != nil && userHasTwoFactor(user) && g.fingerprintMatches(user, challenge.Fingerprint) {
			return user, challenge.Remember, nil
		}
	}

	g.session.Forget(twoFactorChallengeKey)
	g.session.Flash("status", lang.Get(ctx, expiredLoginMessage))

	return nil, false, nil
}

func (g *guard[U]) completeTwoFactorChallenge(ctx context.Context, code string) error {
	if err := g.requireSession("CompleteTwoFactorChallenge"); err != nil {
		return err
	}
	user, remember, err := g.challenged(ctx)
	if err != nil {
		return err
	}
	if user == nil {
		return ErrUnauthenticated
	}

	updater, err := twoFactorUpdaterOf(g.users)
	if err != nil {
		return err
	}
	updated, err := consumeTwoFactorCode(ctx, updater, user, code)
	if err != nil {
		return err
	}

	g.session.Forget(twoFactorChallengeKey)

	return g.completeLogin(ctx, updated, remember)
}

func (g *guard[U]) enableTwoFactor(ctx context.Context) error {
	if err := g.requireSession("EnableTwoFactor"); err != nil {
		return err
	}
	user := g.currentUser()
	if user == nil {
		return ErrUnauthenticated
	}
	tf, err := requireTwoFactorUser(user)
	if err != nil {
		return err
	}
	if tf.TwoFactorCredentials() != nil || g.session.Exists(twoFactorSetupKey) {
		return nil
	}

	encrypter, err := crypt.From(ctx)
	if err != nil {
		return err
	}
	secret, err := generateSecret()
	if err != nil {
		return err
	}
	encryptedSetup, err := encryptSetup(encrypter, tf.TwoFactorAccount(), secret)
	if err != nil {
		return err
	}
	g.session.Put(twoFactorSetupKey, encryptedSetup)

	return nil
}

func (g *guard[U]) pendingTwoFactor(ctx context.Context) (*TwoFactorSetup, error) {
	if err := g.requireSession("PendingTwoFactorSetup"); err != nil {
		return nil, err
	}
	setup, ok, err := g.pendingSetup(ctx)
	if err != nil || !ok {
		return nil, err
	}

	return &TwoFactorSetup{
		secret:  setup.secret.setupKey(),
		account: setup.account,
		issuer:  config.From(ctx).App.Name,
	}, nil
}

func (g *guard[U]) pendingSetup(ctx context.Context) (decryptedSetup, bool, error) {
	payload, ok := g.session.Value[string](twoFactorSetupKey)
	if !ok || payload == "" {
		return decryptedSetup{}, false, nil
	}
	encrypter, err := crypt.From(ctx)
	if err != nil {
		return decryptedSetup{}, false, err
	}
	setup, err := decryptSetup(encrypter, payload)
	if err != nil {
		return decryptedSetup{}, false, err
	}

	return setup, true, nil
}

func (g *guard[U]) confirmTwoFactor(ctx context.Context, code string) error {
	if err := g.requireSession("ConfirmTwoFactor"); err != nil {
		return err
	}
	user := g.currentUser()
	if user == nil {
		return ErrUnauthenticated
	}
	tf, err := requireTwoFactorUser(user)
	if err != nil {
		return err
	}

	setup, ok, err := g.pendingSetup(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return invalidCodeError(ctx)
	}

	key, err := checkTwoFactorLimit(ctx, user, "setup")
	if err != nil {
		return err
	}
	if tf.TwoFactorCredentials() != nil {
		return invalidCodeError(ctx)
	}

	creds, matched, err := setup.secret.confirm(ctx, strings.TrimSpace(code))
	if err != nil {
		return err
	}
	if !matched {
		return invalidCodeError(ctx)
	}

	updated, err := g.changeTwoFactor(ctx, user, storeTwoFactor(creds))
	if err != nil {
		return err
	}
	if err := rate.Clear(ctx, key); err != nil {
		return err
	}

	hooks.DispatchReported(ctx, TwoFactorEnabled[U]{User: *updated})
	hooks.DispatchReported(ctx, RecoveryCodesGenerated[U]{User: *updated})

	return nil
}

func (g *guard[U]) regenerateRecoveryCodes(ctx context.Context) error {
	if err := g.requireSession("RegenerateRecoveryCodes"); err != nil {
		return err
	}
	user := g.currentUser()
	if user == nil {
		return ErrUnauthenticated
	}
	tf, err := requireTwoFactorUser(user)
	if err != nil {
		return err
	}
	existing := tf.TwoFactorCredentials()
	if existing == nil {
		return nil
	}

	creds := existing.clone()
	if err := creds.regenerate(); err != nil {
		return err
	}
	updated, err := g.changeTwoFactor(ctx, user, storeTwoFactor(creds))
	if err != nil {
		return err
	}

	hooks.DispatchReported(ctx, RecoveryCodesGenerated[U]{User: *updated})

	return nil
}

func (g *guard[U]) disableTwoFactor(ctx context.Context) error {
	if err := g.requireSession("DisableTwoFactor"); err != nil {
		return err
	}
	user := g.currentUser()
	if user == nil {
		return ErrUnauthenticated
	}
	tf, err := requireTwoFactorUser(user)
	if err != nil {
		return err
	}

	g.session.Forget(twoFactorSetupKey)
	if tf.TwoFactorCredentials() == nil {
		return nil
	}

	gen, err := randomHex(generationLength)
	if err != nil {
		return err
	}
	token, err := newRememberToken(gen)
	if err != nil {
		return err
	}
	updated, err := g.changeTwoFactor(ctx, user, disableTwoFactor(token))
	if err != nil {
		return err
	}

	hooks.DispatchReported(ctx, TwoFactorDisabled[U]{User: *updated})

	return nil
}

func (g *guard[U]) changeTwoFactor(ctx context.Context, user *U, update TwoFactorUpdate) (*U, error) {
	updater, err := twoFactorUpdaterOf(g.users)
	if err != nil {
		return nil, err
	}
	updated, err := updater.UpdateTwoFactor(ctx, user, update)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, &web.Error{Status: http.StatusConflict, Message: "Your two-factor settings changed. Please try again."}
	}

	if userHasTwoFactor(user) != userHasTwoFactor(updated) {
		g.session.Forget(twoFactorSetupKey)
		g.startSession(updated)
		g.session.DestroyOtherSessions((*updated).AuthIdentifier())
		if g.rememberToken(ctx, user) != "" {
			if token := (*updated).AuthRememberToken(); token != "" {
				g.queueRememberCookie(ctx, updated, token)
			}
		}
	}
	g.set(updated)

	return updated, nil
}

func consumeTwoFactorCode[U Authenticatable](ctx context.Context, updater TwoFactorUpdater[U], user *U, code string) (*U, error) {
	key, err := checkTwoFactorLimit(ctx, user, "login")
	if err != nil {
		return nil, err
	}

	existing := userTwoFactorCredentials(user)
	if existing == nil {
		return nil, invalidCodeError(ctx)
	}

	creds := existing.clone()
	kind, ok := creds.consume(ctx, strings.TrimSpace(code))
	if !ok {
		return nil, twoFactorFailedError(ctx, user)
	}

	updated, err := updater.UpdateTwoFactor(ctx, user, storeTwoFactor(creds))
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, twoFactorFailedError(ctx, user)
	}

	if err := rate.Clear(ctx, key); err != nil {
		return nil, err
	}

	if kind == codeRecovery {
		hooks.DispatchReported(ctx, RecoveryCodeUsed[U]{
			User:      *updated,
			Remaining: len(creds.recoveryCodes),
		})
	}

	return updated, nil
}

func twoFactorFailedError[U Authenticatable](ctx context.Context, user *U) error {
	hooks.DispatchReported(ctx, TwoFactorFailed[U]{User: *user})

	return invalidCodeError(ctx)
}

func invalidCodeError(ctx context.Context) error {
	return &web.InputError{
		Fields:    validation.Errors{{Field: "code", Messages: []string{lang.Get(ctx, invalidCodeMessage)}}},
		DontFlash: []string{"code"},
	}
}

func checkTwoFactorLimit[U Authenticatable](ctx context.Context, user *U, purpose string) (string, error) {
	key := "two_factor:" + purpose + ":" + typeName[U]() + ":" + (*user).AuthIdentifier()
	if _, err := rate.Attempt(ctx, key, rate.PerMinute(5)); err != nil {
		if tooMany, ok := errors.AsType[*rate.TooManyAttemptsError](err); ok {
			hooks.DispatchReported(ctx, TwoFactorThrottled[U]{User: *user, RetryAfter: tooMany.RetryAfter})

			seconds := max(int(math.Ceil(tooMany.RetryAfter.Seconds())), 1)
			message := lang.Choice(ctx, seconds, "Too many attempts. Please try again in :seconds second.", "Too many attempts. Please try again in :seconds seconds.", "seconds", seconds)

			return "", &web.Error{
				Status:  http.StatusTooManyRequests,
				Message: message,
				Header:  tooMany.Header(),
				Err: &web.InputError{
					Fields:    validation.Errors{{Field: "code", Messages: []string{message}}},
					DontFlash: []string{"code"},
				},
			}
		}

		return "", err
	}

	return key, nil
}

func requireTwoFactorUser[U Authenticatable](user *U) (TwoFactorAuthenticatable, error) {
	tf, ok := any(*user).(TwoFactorAuthenticatable)
	if !ok {
		return nil, fmt.Errorf("auth: %s doesn't implement auth.TwoFactorAuthenticatable: add TwoFactorCredentials and TwoFactorAccount methods with value receivers", typeName[U]())
	}

	return tf, nil
}

func userTwoFactorCredentials[U Authenticatable](user *U) *TwoFactorCredentials {
	if user == nil {
		return nil
	}
	tf, ok := any(*user).(TwoFactorAuthenticatable)
	if !ok {
		return nil
	}

	return tf.TwoFactorCredentials()
}

func userHasTwoFactor[U Authenticatable](user *U) bool {
	return userTwoFactorCredentials(user) != nil
}

func twoFactorUpdaterOf[U Authenticatable](users Users[U]) (TwoFactorUpdater[U], error) {
	updater, ok := users.(TwoFactorUpdater[U])
	if !ok {
		return nil, fmt.Errorf("auth: %T doesn't implement auth.TwoFactorUpdater[%s]: embed auth.ModelUsers[%[2]s] or implement UpdateTwoFactor", users, typeName[U]())
	}

	return updater, nil
}

func twoFactorIdentity[U Authenticatable](user *U) []byte {
	if creds := userTwoFactorCredentials(user); creds != nil {
		return creds.identity()
	}
	if gen, ok := tokenGeneration(user); ok {
		return []byte(gen)
	}

	return nil
}

func tokenGeneration[U Authenticatable](user *U) (string, bool) {
	gen, _, ok := strings.Cut((*user).AuthRememberToken(), ":")
	if !ok || len(gen) != generationLength {
		return "", false
	}

	return gen, true
}

func newRememberToken(generation string) (string, error) {
	suffix, err := randomHex(39)
	if err != nil {
		return "", err
	}

	return generation + ":" + suffix, nil
}

func rotateRememberToken[U Authenticatable](user *U) (string, error) {
	if gen, ok := tokenGeneration(user); ok {
		return newRememberToken(gen)
	}

	return newToken(), nil
}

func randomHex(length int) (string, error) {
	const alphabet = "0123456789abcdef"
	raw := make([]byte, length)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth: couldn't generate random token: %w", err)
	}
	for i, b := range raw {
		raw[i] = alphabet[b&15]
	}

	return string(raw), nil
}
