package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/hash"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/rate"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type tfUser struct {
	ID            int64                                       `json:"id"`
	Name          string                                      `json:"name"`
	Email         string                                      `json:"email"`
	Password      string                                      `json:"-"`
	RememberToken *string                                     `json:"-"`
	TwoFactor     *crypt.Encrypted[auth.TwoFactorCredentials] `json:"-"`
	UpdatedAt     time.Time                                   `json:"updated_at"`
}

func (tfUser) TableName() string          { return "users" }
func (u tfUser) AuthIdentifier() string   { return strconv.FormatInt(u.ID, 10) }
func (u tfUser) AuthPassword() string     { return u.Password }
func (u tfUser) TwoFactorAccount() string { return u.Email }
func (u tfUser) AuthRememberToken() string {
	if u.RememberToken == nil {
		return ""
	}
	return *u.RememberToken
}
func (u tfUser) TwoFactorCredentials() *auth.TwoFactorCredentials {
	if u.TwoFactor == nil {
		return nil
	}

	return &u.TwoFactor.Value
}

type tfCodeForm struct {
	Code string `json:"code"`
}

func (f *tfCodeForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Code, rule.Required))
}

type tfPasswordForm struct {
	Password string `json:"password"`
}

func (f *tfPasswordForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Password, rule.Required))
}

type tfTokenForm struct {
	Email      string `json:"email" transform:"lowercase"`
	Password   string `json:"password"`
	DeviceName string `json:"device_name"`
	Code       string `json:"code"`
}

func (f *tfTokenForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Password, rule.Required),
		rule.Field(&f.DeviceName, rule.Required, rule.Max(255)),
	)
}

type tfLoginForm struct {
	Email    string `json:"email" transform:"lowercase"`
	Password string `json:"password"`
	Remember bool   `json:"remember"`
}

func (f *tfLoginForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Password, rule.Required),
	)
}

func tfOptions() laravel.Options {
	cfg := laraveltest.Config()
	cfg.App.Name = "Laravel"
	cfg.Database.URL = "sqlite::memory:"
	cfg.Hashing.Rounds = hash.MinRounds

	return laravel.Options{
		Config:  cfg,
		Drivers: []db.Driver{sqlite.Driver},
		Migrations: []db.Migration{
			{
				Name: "0001_create_users",
				Run: func(ctx context.Context) error {
					return db.From(ctx).Schema().Create(ctx, "users", func(table *db.Blueprint) {
						table.ID()
						table.String("name")
						table.String("email").Unique()
						table.String("password")
						table.RememberToken()
						table.Text("two_factor").Nullable()
						table.Timestamps()
					})
				},
			},
			{Name: "0002_create_personal_access_tokens", Run: auth.CreateTokensTable},
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[tfUser]{})
			m.Tokens = true
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/whoami", func(r *web.Request) *web.Response {
					if user := auth.User[tfUser](r); user != nil {
						return web.Text(user.Name)
					}

					return web.Text("guest")
				})
				route.Middleware(auth.RedirectIfAuthenticated{}).Group(func(route *routing.Router) {
					route.Get("/login", func(r *web.Request) *web.Response {
						status, _ := r.Session().Value[string]("status")
						return web.Text("login:" + status)
					}).Name("login")
					route.Post("/login", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfLoginForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
							return web.Fail(err)
						}
						if r.ExpectsJSON() {
							return web.JSON(map[string]bool{"ok": true})
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
					route.Post("/login-throttled-3", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfLoginForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.AttemptThrottled(r, form.Email, form.Password, form.Remember, rate.PerMinute(3)); err != nil {
							return web.Fail(err)
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
					route.Post("/login-direct", func(r *web.Request) *web.Response {
						email := r.FormValue("email")
						user, err := model.Query[tfUser]().WhereEq("email", email).First(r)
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.Login(r, &user, r.FormValue("remember") == "1"); err != nil {
							return web.Fail(err)
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
					route.Post("/login-with-2fa", func(r *web.Request) *web.Response {
						email := r.FormValue("email")
						user, err := model.Query[tfUser]().WhereEq("email", email).First(r)
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.LoginWithTwoFactor(r, &user, r.FormValue("remember") == "1"); err != nil {
							return web.Fail(err)
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
					route.Get("/two-factor-challenge", func(r *web.Request) *web.Response {
						user, err := auth.ChallengedUser[tfUser](r)
						if err != nil {
							return web.Fail(err)
						}
						if user == nil {
							return web.RedirectRoute("login")
						}

						return web.Text("challenge:" + user.Email)
					}).Name("two-factor.challenge")
					route.Post("/two-factor-challenge", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfCodeForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.CompleteTwoFactorChallenge(r, form.Code); err != nil {
							return web.Fail(err)
						}
						if r.ExpectsJSON() {
							return web.JSON(map[string]string{"user": auth.User[tfUser](r).Email})
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
				})

				route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
					route.Get("/dashboard", func(r *web.Request) *web.Response {
						return web.Text("dashboard:" + auth.User[tfUser](r).Email)
					}).Name("dashboard")
					route.Post("/logout", func(r *web.Request) *web.Response {
						if err := auth.Logout(r); err != nil {
							return web.Fail(err)
						}

						return web.Redirect("/")
					})
					route.Get("/confirm-password", func(r *web.Request) *web.Response {
						return web.Text("confirm-password")
					}).Name("password.confirm")
					route.Post("/confirm-password", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfPasswordForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.ConfirmPassword(r, form.Password); err != nil {
							return web.Fail(err)
						}

						return auth.RedirectIntendedRoute("dashboard")
					})
					route.Post("/logout-other-devices", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfPasswordForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.LogoutOtherDevices(r, form.Password); err != nil {
							return web.Fail(err)
						}

						return web.Text("logged-out-others")
					})
					route.Post("/update-password", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfPasswordForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.UpdatePassword(r, form.Password); err != nil {
							return web.Fail(err)
						}

						return web.Text("password-updated")
					})
				})

				route.Middleware(auth.RequirePassword{}).Group(func(route *routing.Router) {
					route.Get("/settings/security", func(r *web.Request) *web.Response {
						return web.Text("security:" + auth.User[tfUser](r).Email)
					})
					route.Post("/settings/security/action", func(r *web.Request) *web.Response {
						return web.Text("action-ok")
					})
					route.Get("/settings/two-factor", func(r *web.Request) *web.Response {
						user := auth.User[tfUser](r)
						pending, err := auth.PendingTwoFactorSetup(r)
						if err != nil {
							return web.Fail(err)
						}
						var setup any
						if pending != nil {
							svg, err := pending.QRCodeSVG()
							if err != nil {
								return web.Fail(err)
							}
							setup = map[string]string{
								"qrCode": svg,
								"key":    pending.Secret(),
								"url":    pending.OTPAuthURL(),
							}
						}
						var recoveryCodes any
						if creds := user.TwoFactorCredentials(); creds != nil {
							recoveryCodes = creds.RecoveryCodes()
						}

						return web.JSON(map[string]any{
							"enabled":       auth.HasTwoFactor(user),
							"setup":         setup,
							"recoveryCodes": recoveryCodes,
						})
					})
					route.Post("/settings/two-factor", func(r *web.Request) *web.Response {
						if err := auth.EnableTwoFactor(r); err != nil {
							return web.Fail(err)
						}

						return web.Back()
					})
					route.Post("/settings/two-factor/confirm", func(r *web.Request) *web.Response {
						form, err := r.Validate[tfCodeForm]()
						if err != nil {
							return web.Fail(err)
						}
						if err := auth.ConfirmTwoFactor(r, form.Code); err != nil {
							return web.Fail(err)
						}

						return web.Back()
					})
					route.Post("/settings/two-factor/recovery-codes", func(r *web.Request) *web.Response {
						if err := auth.RegenerateRecoveryCodes(r); err != nil {
							return web.Fail(err)
						}

						return web.Back()
					})
					route.Delete("/settings/two-factor", func(r *web.Request) *web.Response {
						if err := auth.DisableTwoFactor(r); err != nil {
							return web.Fail(err)
						}

						return web.Back()
					})
				})

				route.Get("/settings/short-window", func(r *web.Request) *web.Response {
					return web.Text("short-ok")
				}).Middleware(auth.RequirePassword{Within: 15 * time.Minute})
			},
			API: func(route *routing.Router, _ *config.Config) {
				route.Post("/validate", func(r *web.Request) *web.Response {
					form, err := r.Validate[tfLoginForm]()
					if err != nil {
						return web.Fail(err)
					}
					user, err := auth.Validate[tfUser](r, form.Email, form.Password)
					if err != nil {
						return web.Fail(err)
					}
					if user == nil {
						return web.Invalid("email", "These credentials do not match our records.")
					}

					return web.JSON(map[string]any{"id": user.ID, "two_factor": auth.HasTwoFactor(user)})
				})
				route.Post("/tokens", func(r *web.Request) *web.Response {
					form, err := r.Validate[tfTokenForm]()
					if err != nil {
						return web.Fail(err)
					}
					user, err := auth.Validate[tfUser](r, form.Email, form.Password)
					if err != nil {
						return web.Fail(err)
					}
					if user == nil {
						return web.Invalid("email", "These credentials do not match our records.")
					}
					if auth.HasTwoFactor(user) {
						if form.Code == "" {
							return web.JSON(map[string]bool{"two_factor": true})
						}
						if _, err := auth.VerifyTwoFactor(r, user, form.Code); err != nil {
							return web.Fail(err)
						}
					}
					token, err := auth.CreateToken(r, user, form.DeviceName)
					if err != nil {
						return web.Fail(err)
					}

					return web.JSON(map[string]string{"token": token.PlainText()})
				})
				route.Middleware(auth.Authenticate{}).Get("/me", func(r *web.Request) *web.Response {
					return web.JSON(map[string]string{"email": auth.User[tfUser](r).Email})
				})
			},
		},
	}
}

type generatedAccount struct {
	email    string
	passcode string
}

func newAccount(t *testing.T) generatedAccount {
	t.Helper()
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(b[:4])

	return generatedAccount{
		email:    "user-" + id + "@example.com",
		passcode: "pw-" + hex.EncodeToString(b[4:]),
	}
}

func seedTFUser(t *testing.T, client *laraveltest.Client, acct generatedAccount, creds *auth.TwoFactorCredentials) tfUser {
	t.Helper()
	hashed, err := hash.Hasher{Rounds: hash.MinRounds}.Make(acct.passcode)
	if err != nil {
		t.Fatal(err)
	}
	user := tfUser{
		Name:     "Taylor",
		Email:    acct.email,
		Password: hashed,
	}
	if creds != nil {
		user.TwoFactor = new(crypt.NewEncrypted(*creds))
	}
	if err := model.Create(client.Context(), &user); err != nil {
		t.Fatal(err)
	}
	// Reload so TwoFactor.Value holds its stored ciphertext for CAS.
	reloaded, err := model.Find[tfUser](client.Context(), user.ID)
	if err != nil {
		t.Fatal(err)
	}

	return reloaded
}

func authenticatorAppCode(t *testing.T, base32Key string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(base32Key)
	if err != nil {
		t.Fatal(err)
	}
	step := uint64(at.Unix() / 30)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], step)
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[19] & 0x0f
	val := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff

	return fmt.Sprintf("%06d", val%1_000_000)
}

func TestUsersWithTwoFactorEnterACodeAfterTheirPassword(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	// Visiting a protected route stores url.intended.
	client.Get("/dashboard").AssertRedirect("/login")

	// Submitting password starts a challenge without signing in.
	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge").
		AssertGuest()
	client.Get("/whoami").AssertSee("guest")
	client.Get("/two-factor-challenge").AssertOK().AssertSee("challenge:" + acct.email)
	dispatched.AssertDispatchedTimes[auth.TwoFactorChallenged[tfUser]](1)
	dispatched.AssertNotDispatched[auth.LoggedIn[tfUser]]()

	// Completing the challenge signs in and honors url.intended.
	client.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)
	client.Get("/whoami").AssertSee("Taylor")
	dispatched.AssertDispatchedTimes[auth.LoggedIn[tfUser]](1)
	// Visiting challenge while signed in redirects away.
	client.Get("/two-factor-challenge").AssertRedirect("/dashboard")
}

func TestLoginSignsInAnEnrolledUserAndClearsPendingChallenge(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge").
		AssertGuest()

	// Direct auth.Login signs in unconditionally and clears pending challenge.
	client.Post("/login-direct", url.Values{"email": {acct.email}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user).
		AssertSessionMissing("auth.two_factor_challenge")
}

func TestLoginWithTwoFactorRequiresSecondFactorBeforeRemembering(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	client.Post("/login-with-2fa", url.Values{"email": {acct.email}, "remember": {"1"}}).
		AssertRedirect("/two-factor-challenge").
		AssertGuest().
		AssertCookieMissing("remember_web")

	client.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user).
		AssertCookiePresent("remember_web")
}

func TestJSONClientsReceiveTwoFactorPromptAndStatusCodes(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)

	client.PostJSON("/login", map[string]any{"email": acct.email, "password": acct.passcode}).
		AssertOK().
		AssertExactJSON(map[string]any{"two_factor": true}).
		AssertGuest()

	for range 5 {
		client.PostJSON("/two-factor-challenge", map[string]any{"code": "000000"}).
			AssertStatus(http.StatusUnprocessableEntity).
			AssertInvalid("code")
	}

	client.PostJSON("/two-factor-challenge", map[string]any{"code": creds.CurrentCode(client.Context())}).
		AssertStatus(http.StatusTooManyRequests).
		AssertHeaderPresent("Retry-After").
		AssertHeaderPresent("X-RateLimit-Limit").
		AssertInvalid("code")

	client.Travel(time.Minute)
	client.PostJSON("/two-factor-challenge", map[string]any{"code": creds.CurrentCode(client.Context())}).
		AssertOK().
		AssertJSONPath("user", acct.email)
}

func TestValidateReturnsEnrolledUserWithoutStartingChallenge(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	client.PostJSON("/api/validate", map[string]any{"email": acct.email, "password": acct.passcode}).
		AssertOK().
		AssertJSONPath("id", float64(user.ID)).
		AssertJSONPath("two_factor", true)

	// Validate enforces 5/min throttling too.
	for range 5 {
		client.PostJSON("/api/validate", map[string]any{"email": acct.email, "password": "wrong"}).
			AssertStatus(http.StatusUnprocessableEntity)
	}
	client.PostJSON("/api/validate", map[string]any{"email": acct.email, "password": acct.passcode}).
		AssertStatus(http.StatusTooManyRequests).
		AssertHeaderPresent("Retry-After").
		AssertInvalid("email")
}

func TestUsersWithoutTwoFactorSignInImmediatelyThroughEitherFlow(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)
	client.Post("/logout", nil).AssertRedirect("/")

	client.Post("/login-with-2fa", url.Values{"email": {acct.email}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)
}

func TestChallengeKeepsRememberMeFromLoginForm(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)

	// Without remember: no remember cookie.
	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge")
	client.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertRedirect("/dashboard").
		AssertCookieMissing("remember_web")
	client.Post("/logout", nil)

	// With remember: remember cookie is set after challenge and restores session.
	client.Travel(30 * time.Second)
	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).
		AssertRedirect("/two-factor-challenge").
		AssertCookieMissing("remember_web")
	client.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertRedirect("/dashboard").
		AssertCookiePresent("remember_web")

	client.SetCookie(tfOptions().Config.Session.Cookie, "")
	client.Get("/whoami").AssertSee("Taylor")
}

func TestEachAuthenticatorCodeWorksOnce(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	code := creds.CurrentCode(client.Context())
	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge")
	client.Post("/two-factor-challenge", url.Values{"code": {"  " + code + "  "}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)

	// Replaying the same code in another session fails and dispatches TwoFactorFailed.
	second := client.NewBrowser()
	second.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge")
	second.Post("/two-factor-challenge", url.Values{"code": {code}}).
		AssertInvalidMessage("code", "The provided two-factor authentication code was invalid.").
		AssertSessionMissingInput("code").
		AssertGuest()
	dispatched.AssertDispatchedTimes[auth.TwoFactorFailed[tfUser]](1)

	// The next 30-second window succeeds.
	client.Travel(30 * time.Second)
	second.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)

	// Concurrent replay of the same authenticator code lets only one session win.
	client.Travel(30 * time.Second)
	nextCode := creds.CurrentCode(client.Context())
	r1, r2 := client.NewBrowser(), client.NewBrowser()
	r1.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")
	r2.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")

	var wins atomic.Int32
	var start sync.WaitGroup
	start.Add(1)
	var wg sync.WaitGroup
	for _, b := range []*laraveltest.Client{r1, r2} {
		wg.Go(func() {
			start.Wait()
			res := b.PostJSON("/two-factor-challenge", map[string]string{"code": nextCode})
			if res.Status == http.StatusOK {
				wins.Add(1)
			} else if res.Status != http.StatusUnprocessableEntity {
				t.Errorf("unexpected status %d: %s", res.Status, res.Body)
			}
		})
	}
	start.Done()
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("%d sessions redeemed the same authenticator code, want 1", wins.Load())
	}
	dispatched.AssertDispatchedTimes[auth.TwoFactorFailed[tfUser]](2)
}

func TestRecoveryCodesLogInOnceAndAreRemoved(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	user := seedTFUser(t, client, acct, &creds)

	codes := creds.RecoveryCodes()
	// Spend every recovery code (testing case-insensitivity and whitespace on the first).
	for i, recovery := range codes {
		browser := client.NewBrowser()
		browser.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
			AssertRedirect("/two-factor-challenge")
		submitted := recovery
		if i == 0 {
			submitted = " " + strings.ToUpper(recovery) + " "
		}
		browser.Post("/two-factor-challenge", url.Values{"code": {submitted}}).
			AssertRedirect("/dashboard").
			AssertAuthenticatedAs(&user)
		wantRemaining := len(codes) - i - 1
		dispatched.AssertDispatched(func(e auth.RecoveryCodeUsed[tfUser]) bool {
			return e.User.ID == user.ID && e.Remaining == wantRemaining
		})
	}

	// Reusing a spent code fails.
	retry := client.NewBrowser()
	retry.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/two-factor-challenge")
	retry.Post("/two-factor-challenge", url.Values{"code": {codes[0]}}).
		AssertInvalidMessage("code", "The provided two-factor authentication code was invalid.").
		AssertGuest()

	// All codes spent: settings JSON shows [] (not null) while still enabled.
	client.Refresh(&user)
	client.ActingAs(&user).PasswordConfirmed().Get("/settings/two-factor").
		AssertOK().
		AssertJSONPath("enabled", true).
		AssertJSONPath("recoveryCodes", []any{})
}

func TestTwoSessionsCannotRedeemSameRecoveryCode(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)
	recovery := creds.RecoveryCodes()[0]

	b1, b2 := client.NewBrowser(), client.NewBrowser()
	b1.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")
	b2.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")

	var wins atomic.Int32
	var start sync.WaitGroup
	start.Add(1)
	var wg sync.WaitGroup
	for _, b := range []*laraveltest.Client{b1, b2} {
		wg.Go(func() {
			start.Wait()
			res := b.PostJSON("/two-factor-challenge", map[string]string{"code": recovery})
			if res.Status == http.StatusOK {
				wins.Add(1)
			} else if res.Status != http.StatusUnprocessableEntity {
				t.Errorf("unexpected status %d: %s", res.Status, res.Body)
			}
		})
	}
	start.Done()
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("%d sessions redeemed the same recovery code, want 1", wins.Load())
	}
	dispatched.AssertDispatchedTimes[auth.RecoveryCodeUsed[tfUser]](1)
	dispatched.AssertDispatchedTimes[auth.TwoFactorFailed[tfUser]](1)
}

func TestFiveWrongCodesAMinuteLockTheChallenge(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)

	client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")
	for range 5 {
		client.Post("/two-factor-challenge", url.Values{"code": {"000000"}}).AssertInvalid("code")
	}

	// Starting a brand-new login does not reset the two-factor code limit.
	fresh := client.NewBrowser()
	fresh.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")
	fresh.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
		AssertInvalidMessage("code", "Too many attempts. Please try again in 12 seconds.").
		AssertSessionMissingInput("code").
		AssertGuest()

	dispatched.AssertDispatchedTimes[auth.TwoFactorFailed[tfUser]](5)
	dispatched.AssertDispatchedTimes[auth.TwoFactorThrottled[tfUser]](1)
	dispatched.AssertDispatched(func(e auth.TwoFactorThrottled[tfUser]) bool {
		return e.RetryAfter > 0
	})
}

func TestChallengesEndAfterTenMinutesOrAccountChanges(t *testing.T) {
	t.Run("expires after 10 minutes", func(t *testing.T) {
		client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
		client.Freeze()
		acct := newAccount(t)
		creds, err := auth.GenerateTwoFactorCredentials(client.Context())
		if err != nil {
			t.Fatal(err)
		}
		seedTFUser(t, client, acct, &creds)

		client.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")
		client.Travel(10 * time.Minute)
		client.Get("/two-factor-challenge").
			AssertRedirect("/login").
			AssertSessionHas("status", "Your login has expired. Please log in again.")
	})

	t.Run("invalidated by password change", func(t *testing.T) {
		client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
		client.Freeze()
		acct := newAccount(t)
		creds, err := auth.GenerateTwoFactorCredentials(client.Context())
		if err != nil {
			t.Fatal(err)
		}
		user := seedTFUser(t, client, acct, &creds)

		challenged := client.NewBrowser()
		challenged.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")

		// Another session changes the user's password.
		client.ActingAs(&user).Post("/update-password", url.Values{"password": {"new-password-123"}}).AssertOK()

		challenged.Post("/two-factor-challenge", url.Values{"code": {creds.CurrentCode(client.Context())}}).
			AssertRedirect("/login").
			AssertSessionHas("status", "Your login has expired. Please log in again.").
			AssertGuest()
	})

	t.Run("invalidated by authenticator change", func(t *testing.T) {
		client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
		client.Freeze()
		acct := newAccount(t)
		creds, err := auth.GenerateTwoFactorCredentials(client.Context())
		if err != nil {
			t.Fatal(err)
		}
		user := seedTFUser(t, client, acct, &creds)

		challenged := client.NewBrowser()
		challenged.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/two-factor-challenge")

		// Another session disables and re-enables with a new authenticator.
		owner := client.NewBrowser()
		owner.ActingAs(&user).PasswordConfirmed().Delete("/settings/two-factor").AssertRedirect("/")
		client.Refresh(&user)
		setup := owner.ActingAs(&user).PasswordConfirmed().Post("/settings/two-factor", nil)
		owner.ActingAs(&user).Post("/settings/two-factor/confirm", url.Values{"code": {setup.TwoFactorCode()}}).AssertRedirect("/")

		challenged.Get("/two-factor-challenge").
			AssertRedirect("/login").
			AssertSessionHas("status", "Your login has expired. Please log in again.")
	})
}

func TestSetupReportsThrottledCodesWithoutReportingFailedLogin(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	authed := client.ActingAs(&user).PasswordConfirmed()
	authed.Post("/settings/two-factor", nil).AssertRedirect("/")

	for range 5 {
		authed.Post("/settings/two-factor/confirm", url.Values{"code": {"000000"}}).
			AssertInvalid("code").
			AssertSessionMissingInput("code")
	}

	authed.Post("/settings/two-factor/confirm", url.Values{"code": {"000000"}}).
		AssertInvalidMessage("code", "Too many attempts. Please try again in 12 seconds.").
		AssertSessionMissingInput("code")

	dispatched.AssertDispatchedTimes[auth.TwoFactorThrottled[tfUser]](1)
	dispatched.AssertNotDispatched[auth.TwoFactorFailed[tfUser]]()
	dispatched.AssertNotDispatched[auth.LoginFailed[tfUser]]()
}

func TestUsersTurnOnTwoFactorWithScannedSecret(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	// Sign in on two devices.
	laptop, phone := client, client.NewBrowser()
	laptop.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")
	phone.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")

	type settingsPayload struct {
		Enabled       bool              `json:"enabled"`
		Setup         map[string]string `json:"setup"`
		RecoveryCodes []string          `json:"recoveryCodes"`
	}

	laptop.PasswordConfirmed()
	setupRes := laptop.Post("/settings/two-factor", nil).AssertRedirect("/")
	settings := laptop.Get("/settings/two-factor").AssertOK().
		AssertJSONPath("enabled", false).
		AssertJSONPath("recoveryCodes", nil).
		JSON[settingsPayload]()
	key1 := settings.Setup["key"]
	svg := settings.Setup["qrCode"]
	if !strings.HasPrefix(svg, "<svg ") {
		t.Fatalf("expected SVG QR code, got %q", svg)
	}

	// Calling enable again keeps the same setup key.
	laptop.Post("/settings/two-factor", nil).AssertRedirect("/settings/two-factor")
	if key2 := laptop.Get("/settings/two-factor").JSON[settingsPayload]().Setup["key"]; key2 != key1 {
		t.Fatalf("second EnableTwoFactor changed setup key from %q to %q", key1, key2)
	}

	// Confirm using setupRes.TwoFactorCode() (matching the scanned authenticator secret).
	code := setupRes.TwoFactorCode()
	if appCode := authenticatorAppCode(t, key1, client.Now()); code != appCode {
		t.Fatalf("TwoFactorCode() = %q, authenticator app = %q", code, appCode)
	}

	laptop.Post("/settings/two-factor/confirm", url.Values{"code": {code}}).
		AssertRedirect("/settings/two-factor").
		AssertValid()

	client.Refresh(&user)
	if !auth.HasTwoFactor(&user) {
		t.Fatal("user should have two-factor authentication enabled")
	}
	if len(user.TwoFactorCredentials().RecoveryCodes()) != 8 {
		t.Fatalf("got %d recovery codes, want 8", len(user.TwoFactorCredentials().RecoveryCodes()))
	}

	dispatched.AssertDispatchedTimes[auth.TwoFactorEnabled[tfUser]](1)
	dispatched.AssertDispatchedTimes[auth.RecoveryCodesGenerated[tfUser]](1)

	// Enabling again while already enrolled does not create a new pending setup.
	laptop.Post("/settings/two-factor", nil).AssertRedirect("/settings/two-factor")
	laptop.Get("/settings/two-factor").AssertOK().
		AssertJSONPath("enabled", true).
		AssertJSONPath("setup", nil)

	// Confirming logged out other devices while keeping laptop signed in.
	laptop.Get("/whoami").AssertSee("Taylor")
	phone.Get("/whoami").AssertSee("guest")
}

func TestTwoFactorCodeFollowsTravel(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	type settingsPayload struct {
		Setup map[string]string `json:"setup"`
	}

	setupRes := client.ActingAs(&user).PasswordConfirmed().Post("/settings/two-factor", nil)
	key := client.ActingAs(&user).Get("/settings/two-factor").JSON[settingsPayload]().Setup["key"]

	client.Travel(60 * time.Second)
	got := setupRes.TwoFactorCode()
	want := authenticatorAppCode(t, key, client.Now())
	if got != want {
		t.Fatalf("TwoFactorCode after Travel = %q, want %q", got, want)
	}
}

func TestLoggingInAsSomeoneElseForgetsPendingSetup(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	acct1, acct2 := newAccount(t), newAccount(t)
	seedTFUser(t, client, acct1, nil)
	seedTFUser(t, client, acct2, nil)

	type settingsPayload struct {
		Setup map[string]string `json:"setup"`
	}

	client.Post("/login", url.Values{"email": {acct1.email}, "password": {acct1.passcode}}).AssertRedirect("/dashboard")
	client.PasswordConfirmed().Post("/settings/two-factor", nil).AssertRedirect("/")
	if key := client.Get("/settings/two-factor").AssertOK().JSON[settingsPayload]().Setup["key"]; key == "" {
		t.Fatal("expected pending setup key")
	}

	// Signing in as user 2 clears user 1's pending setup and password confirmation.
	client.Post("/logout", nil)
	client.Post("/login", url.Values{"email": {acct2.email}, "password": {acct2.passcode}}).AssertRedirect("/dashboard")
	client.Get("/settings/two-factor").AssertRedirect("/confirm-password")
	client.PasswordConfirmed().Get("/settings/two-factor").AssertOK().AssertJSONPath("setup", nil)
}

func TestUsersTurnOffTwoFactorAndRegenerateRecoveryCodes(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	// Capture a pre-enrollment session and remember cookie on an attacker device.
	oldDevice := client.NewBrowser()
	oldDevice.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")
	oldRememberCookie, hasRemember := oldDevice.Cookie("remember_web")
	if !hasRemember {
		t.Fatal("expected remember_web cookie on pre-enrollment login")
	}

	// Enroll on laptop.
	laptop := client
	laptop.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")
	laptop.PasswordConfirmed()
	setup := laptop.Post("/settings/two-factor", nil)
	laptop.Post("/settings/two-factor/confirm", url.Values{"code": {setup.TwoFactorCode()}}).AssertRedirect("/")
	client.Refresh(&user)
	initialCodes := user.TwoFactorCredentials().RecoveryCodes()

	// Sign in on a second device with 2FA enabled.
	client.Travel(30 * time.Second)
	phone := client.NewBrowser()
	phone.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/two-factor-challenge")
	phone.Post("/two-factor-challenge", url.Values{"code": {user.TwoFactorCredentials().CurrentCode(client.Context())}}).AssertRedirect("/dashboard")

	// Regenerating recovery codes replaces all 8 without logging out phone.
	laptop.Post("/settings/two-factor/recovery-codes", nil).AssertRedirect("/")
	client.Refresh(&user)
	newCodes := user.TwoFactorCredentials().RecoveryCodes()
	if len(newCodes) != 8 || slices.Equal(initialCodes, newCodes) {
		t.Fatalf("recovery codes were not regenerated: old=%v new=%v", initialCodes, newCodes)
	}
	phone.Get("/whoami").AssertSee("Taylor")
	dispatched.AssertDispatchedTimes[auth.RecoveryCodesGenerated[tfUser]](2)

	// Disabling removes credentials, logs out phone, and rotates remember token generation
	// so the pre-enrollment remember cookie cannot restore the session.
	laptop.Delete("/settings/two-factor").AssertRedirect("/")
	client.Refresh(&user)
	if auth.HasTwoFactor(&user) {
		t.Fatal("user should no longer have two-factor authentication")
	}
	dispatched.AssertDispatchedTimes[auth.TwoFactorDisabled[tfUser]](1)
	laptop.Get("/whoami").AssertSee("Taylor")
	phone.Get("/whoami").AssertSee("guest")

	// Replaying the pre-enrollment remember cookie after disable must still fail.
	replay := client.NewBrowser()
	replay.SetCookie("remember_web", oldRememberCookie)
	replay.Get("/whoami").AssertSee("guest")

	// Logging out preserves the generation prefix while rotating the suffix.
	tokenBeforeLogout := user.AuthRememberToken()
	genBefore, _, ok := strings.Cut(tokenBeforeLogout, ":")
	if !ok || len(genBefore) != 20 {
		t.Fatalf("expected 20-char generation prefix in remember_token after disable, got %q", tokenBeforeLogout)
	}
	laptop.Post("/logout", nil).AssertRedirect("/")
	client.Refresh(&user)
	genAfter, _, ok := strings.Cut(user.AuthRememberToken(), ":")
	if !ok || genAfter != genBefore || user.AuthRememberToken() == tokenBeforeLogout {
		t.Fatalf("logout should keep generation %q and rotate suffix, got %q", genBefore, user.AuthRememberToken())
	}

	// Disabling cancels a pending setup without dispatching TwoFactorDisabled again.
	laptop.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}}).AssertRedirect("/dashboard")
	laptop.PasswordConfirmed().Post("/settings/two-factor", nil).AssertRedirect("/")
	laptop.Delete("/settings/two-factor").AssertRedirect("/")
	laptop.Get("/settings/two-factor").AssertOK().AssertJSONPath("setup", nil)
	dispatched.AssertDispatchedTimes[auth.TwoFactorDisabled[tfUser]](1)
}

func TestStatelessAPIRoutesVerifyTwoFactorCodes(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)

	// Missing code returns {"two_factor": true}.
	client.PostJSON("/api/tokens", map[string]string{
		"email":       strings.ToUpper(acct.email),
		"password":    acct.passcode,
		"device_name": "iPhone",
	}).AssertOK().AssertExactJSON(map[string]any{"two_factor": true})

	// Valid TOTP issues token.
	code := creds.CurrentCode(client.Context())
	res := client.PostJSON("/api/tokens", map[string]string{
		"email":       acct.email,
		"password":    acct.passcode,
		"device_name": "iPhone",
		"code":        code,
	}).AssertOK()
	token := res.JSON[map[string]string]()["token"]
	client.WithToken(token).Get("/api/me").AssertOK().AssertJSONPath("email", acct.email)

	// Replaying the same TOTP fails with 422.
	client.PostJSON("/api/tokens", map[string]string{
		"email":       acct.email,
		"password":    acct.passcode,
		"device_name": "iPad",
		"code":        code,
	}).AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("code")

	// Recovery code works once.
	recovery := creds.RecoveryCodes()[0]
	client.PostJSON("/api/tokens", map[string]string{
		"email":       acct.email,
		"password":    acct.passcode,
		"device_name": "iPad",
		"code":        recovery,
	}).AssertOK()
	dispatched.AssertDispatchedTimes[auth.RecoveryCodeUsed[tfUser]](1)

	// Five bad codes throttle with 429 and Retry-After.
	for range 5 {
		client.PostJSON("/api/tokens", map[string]string{
			"email":       acct.email,
			"password":    acct.passcode,
			"device_name": "iPad",
			"code":        "000000",
		}).AssertStatus(http.StatusUnprocessableEntity)
	}
	client.PostJSON("/api/tokens", map[string]string{
		"email":       acct.email,
		"password":    acct.passcode,
		"device_name": "iPad",
		"code":        creds.RecoveryCodes()[1],
	}).AssertStatus(http.StatusTooManyRequests).
		AssertHeaderPresent("Retry-After").
		AssertInvalid("code")
}

func TestTwoFactorUserRequiresNamedChallengeRouteAtStartup(t *testing.T) {
	opts := tfOptions()
	opts.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Get("/login", func(*web.Request) *web.Response { return web.Text("login") }).Name("login")
	}

	_, err := laravel.New(opts)
	if err == nil || !strings.Contains(err.Error(), `two-factor.challenge`) {
		t.Fatalf("laravel.New = %v, want error requiring route named two-factor.challenge", err)
	}
}

func TestTwoFactorTokenOnlyAppBootsWithoutChallengeRoute(t *testing.T) {
	opts := tfOptions()
	opts.Routes.Web = nil

	client := laraveltest.New(t, opts, laraveltest.RefreshDatabase)
	acct := newAccount(t)
	creds, err := auth.GenerateTwoFactorCredentials(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedTFUser(t, client, acct, &creds)

	res := client.PostJSON("/api/tokens", map[string]string{
		"email":       acct.email,
		"password":    acct.passcode,
		"device_name": "iPhone",
		"code":        creds.CurrentCode(client.Context()),
	}).AssertOK()
	token := res.JSON[map[string]string]()["token"]
	client.WithToken(token).Get("/api/me").AssertOK().AssertJSONPath("email", acct.email)
}

func TestPasswordConfirmationAndLogoutOtherDevices(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	dispatched := eventtest.New(client)
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	// Guest is redirected to login.
	client.NewBrowser().Get("/settings/security").AssertRedirect("/login")

	// Signed-in user without confirmation is redirected to password.confirm.
	laptop, phone := client, client.NewBrowser()
	laptop.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")
	phone.Post("/login", url.Values{"email": {acct.email}, "password": {acct.passcode}, "remember": {"1"}}).AssertRedirect("/dashboard")

	laptop.Get("/settings/security").AssertRedirect("/confirm-password")
	laptop.GetJSON("/settings/security").AssertStatus(http.StatusLocked)

	// Wrong password fails on "password".
	laptop.Post("/confirm-password", url.Values{"password": {"wrong"}}).
		AssertInvalidMessage("password", "The provided password is incorrect.")

	// Correct password confirms and returns to intended URL.
	laptop.Post("/confirm-password", url.Values{"password": {acct.passcode}}).
		AssertRedirect("/settings/security")
	laptop.Get("/settings/security").AssertOK().AssertSee("security:" + acct.email)

	// Custom Within window expires after 15 minutes; default 3h window still passes.
	laptop.Travel(15 * time.Minute)
	laptop.Get("/settings/short-window").AssertRedirect("/confirm-password")
	laptop.Get("/settings/security").AssertOK()

	// Default window expires at 3 hours.
	laptop.Travel(3 * time.Hour)
	laptop.Get("/settings/security").AssertRedirect("/confirm-password")

	// Non-GET with same-origin Referer remembers the form page; cross-origin Referer clears intended.
	laptop.From("/settings/security").Post("/settings/security/action", nil).AssertRedirect("/confirm-password")
	laptop.Post("/confirm-password", url.Values{"password": {acct.passcode}}).AssertRedirect("/settings/security")

	laptop.Travel(4 * time.Hour)
	laptop.From("https://evil.example/phish").Post("/settings/security/action", nil).AssertRedirect("/confirm-password")
	laptop.Post("/confirm-password", url.Values{"password": {acct.passcode}}).AssertRedirect("/dashboard")

	// PasswordConfirmed preserves an active logged-in session AND works with ActingAs.
	laptop.Travel(4 * time.Hour)
	laptop.PasswordConfirmed().Get("/settings/security").AssertOK().AssertSee("security:" + acct.email)
	client.NewBrowser().ActingAs(&user).PasswordConfirmed().Get("/settings/security").AssertOK()

	// LogoutOtherDevices checks password, logs out phone, dispatches OtherDevicesLoggedOut without PasswordUpdated.
	laptop.Post("/logout-other-devices", url.Values{"password": {"wrong"}}).
		AssertInvalidMessage("password", "The provided password is incorrect.")
	laptop.Post("/logout-other-devices", url.Values{"password": {acct.passcode}}).AssertOK()
	dispatched.AssertDispatchedTimes[auth.OtherDevicesLoggedOut[tfUser]](1)
	dispatched.AssertNotDispatched[auth.PasswordUpdated[tfUser]]()
	laptop.Get("/whoami").AssertSee("Taylor")
	phone.Get("/whoami").AssertSee("guest")

	// UpdatePassword dispatches both OtherDevicesLoggedOut and PasswordUpdated.
	laptop.Post("/update-password", url.Values{"password": {"newer-passcode-999"}}).AssertOK()
	dispatched.AssertDispatchedTimes[auth.OtherDevicesLoggedOut[tfUser]](2)
	dispatched.AssertDispatchedTimes[auth.PasswordUpdated[tfUser]](1)

	// Without a password.confirm route, RequirePassword returns 423 even for browsers.
	noConfirmOpts := tfOptions()
	noConfirmOpts.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Get("/two-factor-challenge", func(*web.Request) *web.Response { return web.Text("c") }).Name("two-factor.challenge")
		route.Get("/secret", func(*web.Request) *web.Response { return web.Text("ok") }).Middleware(auth.RequirePassword{})
	}
	noConfirmClient := laraveltest.New(t, noConfirmOpts, laraveltest.RefreshDatabase).WithoutRedirects()
	u2 := seedTFUser(t, noConfirmClient, newAccount(t), nil)
	noConfirmClient.ActingAs(&u2).Get("/secret").AssertStatus(http.StatusLocked)
}

func TestDefaultLoginThrottlingAndSeparateLimitKeys(t *testing.T) {
	client := laraveltest.New(t, tfOptions(), laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	seedTFUser(t, client, acct, nil)

	// Default Attempt allows 5 attempts/minute and returns 429 JSON on the 6th.
	for range 5 {
		client.PostJSON("/login", map[string]string{"email": acct.email, "password": "wrong"}).
			AssertStatus(http.StatusUnprocessableEntity)
	}
	client.PostJSON("/login", map[string]string{"email": acct.email, "password": acct.passcode}).
		AssertStatus(http.StatusTooManyRequests).
		AssertHeaderPresent("Retry-After").
		AssertInvalid("email")

	// A route with a different limit (3/min) uses its own key and still allows login.
	client.Post("/login-throttled-3", url.Values{"email": {acct.email}, "password": {acct.passcode}}).
		AssertRedirect("/dashboard")
}

type queuedTwoFactorJob struct {
	User tfUser `queue:"model"`
}

func (j queuedTwoFactorJob) Handle(ctx context.Context) error {
	if !auth.HasTwoFactor(&j.User) {
		return fmt.Errorf("reloaded user lost two-factor credentials")
	}

	return nil
}

func TestQueuedListenerReloadsUserWithEncryptedTwoFactorCredentials(t *testing.T) {
	var ran atomic.Bool
	opts := tfOptions()
	opts.Listeners = []laravel.Listener{
		laravel.ListenQueued(func(e auth.TwoFactorEnabled[tfUser]) queuedTwoFactorJob {
			ran.Store(true)
			return queuedTwoFactorJob{User: e.User}
		}),
	}
	client := laraveltest.New(t, opts, laraveltest.RefreshDatabase).WithoutRedirects()
	client.Freeze()
	acct := newAccount(t)
	user := seedTFUser(t, client, acct, nil)

	authed := client.ActingAs(&user).PasswordConfirmed()
	setup := authed.Post("/settings/two-factor", nil)
	authed.Post("/settings/two-factor/confirm", url.Values{"code": {setup.TwoFactorCode()}}).
		AssertRedirect("/").
		AssertValid()

	if !ran.Load() {
		t.Fatal("queued listener for TwoFactorEnabled did not run")
	}
}
