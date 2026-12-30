package auth_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/db"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mailtest"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

func browserAPI(tokens bool) laravel.Options {
	o := tokenOptions()
	configure := o.Middleware
	o.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		configure(m, cfg)
		m.Tokens = tokens
		m.StatefulAPI = true
		m.Replace(middleware.HandleCORS{Paths: []string{"v1/*"}, AllowedOrigins: []string{"https://app.example.com"}, AllowCredentials: true})
	}
	o.Routes.Web = func(route *routing.Router, cfg *config.Config) {
		webRoutes(route, cfg)
		route.Get("/previous", func(r *web.Request) *web.Response { return web.Back() })
	}
	return o
}

func TestStatefulAPIProtectsBrowserWritesAndNeverFallsBackFromAuthorization(t *testing.T) {
	client := laraveltest.New(t, browserAPI(true), laraveltest.RefreshDatabase)
	user := createUser(t, client, "Browser", "browser@example.com", "secret")
	other := createUser(t, client, "Phone", "phone@example.com", "secret")
	phone := issue(t, client.Context(), &other, auth.WithScopes("read"))

	client.Get("/v1/me").AssertUnauthorized().AssertHeader("WWW-Authenticate", "Bearer").AssertHeaderMissing("Set-Cookie")
	client.Get("/v1/orders").AssertUnauthorized().AssertHeader("WWW-Authenticate", `Bearer scope="read export"`)
	client.WithHeader("Sec-Fetch-Site", "").PostJSON("/v1/orders", nil).AssertUnauthorized().AssertHeaderMissing("Set-Cookie")
	client.DeleteJSON("/v1/current").AssertUnauthorized().AssertHeaderMissing("WWW-Authenticate")
	client.Get("/v1/public").AssertOK().AssertJSONPath("write", false).AssertJSONPath("session", false)
	login := client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}, "remember": {"1"}}).AssertRedirect("/dashboard")
	client.Get("/dashboard").AssertOK()
	client.Get("/v1/me").AssertOK().AssertJSONPath("user.name", user.Name).AssertJSONPath("token", nil).AssertJSONPath("session", true)
	client.Get("/previous").AssertRedirect("/dashboard")
	sibling := client.WithHeader("Sec-Fetch-Site", "same-site")
	sibling.PostJSON("/v1/orders", nil).AssertForbidden().AssertHeader("X-CSRF-Error", "token-mismatch")
	var xsrf string
	for _, header := range login.Header.Values("Set-Cookie") {
		if c, err := http.ParseSetCookie(header); err == nil && c.Name == "XSRF-TOKEN" {
			xsrf = cookie.Unescape(c.Value)
		}
	}
	sibling.WithHeader("X-XSRF-TOKEN", xsrf).PostJSON("/v1/orders", nil).AssertOK()
	client.WithHeader("Sec-Fetch-Site", "cross-site").Get("/v1/me").AssertUnauthorized().AssertHeaderMissing("Set-Cookie")

	preflight := httptest.NewRequest(http.MethodOptions, "/v1/orders", nil)
	preflight.Header.Set("Origin", "https://app.example.com")
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	client.Do(preflight).AssertNoContent().AssertHeader("Access-Control-Allow-Credentials", "true").AssertHeaderMissing("Set-Cookie")

	sibling.WithHeader("Authorization", "bEaReR "+phone.PlainText()).Get("/v1/me").AssertOK().
		AssertJSONPath("user.name", other.Name).AssertJSONPath("session", false).AssertHeaderMissing("Set-Cookie")
	sibling.WithToken(phone.PlainText()).PostJSON("/v1/orders", nil).AssertForbidden().AssertHeaderMissing("X-CSRF-Error")
	if err := phone.Token.Revoke(client.Context()); err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"", "Basic example", "Bearer "} {
		client.WithHeader("Authorization", header).Get("/v1/me").AssertUnauthorized().AssertHeader("WWW-Authenticate", "Bearer").AssertHeaderMissing("Set-Cookie")
	}
	for _, value := range []string{"malformed", phone.PlainText()} {
		client.WithToken(value).Get("/v1/me").AssertUnauthorized().AssertHeader("WWW-Authenticate", `Bearer error="invalid_token"`).AssertHeaderMissing("Set-Cookie")
	}
	client.SetCookie(laraveltest.Config().Session.Cookie, "")
	client.Get("/v1/me").AssertOK().AssertJSONPath("remember", true).AssertJSONPath("user.name", user.Name)
}

func TestStatefulAPIWorksWithoutTokensOrTheirTable(t *testing.T) {
	o := browserAPI(false)
	o.Migrations = o.Migrations[:1]
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	user := createUser(t, client, "Browser", "browser@example.com", "secret")
	client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}}).AssertRedirect("/dashboard")
	client.Get("/v1/orders").AssertOK()
	client.WithToken("unknown").Get("/v1/me").AssertUnauthorized().AssertHeaderMissing("WWW-Authenticate")
	if _, err := auth.CreateToken(client.Context(), &user, "Phone"); err == nil || !strings.Contains(err.Error(), "m.Tokens = true") {
		t.Fatalf("disabled token issuance: %v", err)
	}
}

func TestTokenScopesApplyOnlyToTheCaller(t *testing.T) {
	o := tokenOptions()
	routes := o.Routes.API
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		routes(route, cfg)
		route.Get("/policy", func(r *web.Request) *web.Response {
			token := auth.CurrentToken(r)
			if token != nil {
				token.Scopes[0] = "*"
				*token.ExpiresAt = time.Time{}
				*token.LastUsedAt = time.Time{}
			}
			write := func(ctx context.Context, user *User) error { return auth.Allow(auth.TokenCanFor(ctx, user, "write")) }
			return web.JSON(map[string]any{
				"caller": auth.Authorize(r, write) == nil,
				"other":  auth.AuthorizeFor(r, &User{ID: 999}, write) == nil,
				"token":  auth.CurrentToken(r),
			})
		})
	}
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase).FreezeSecond()
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	ctx := client.Context()
	read := issue(t, ctx, &user, auth.WithScopes("read"), auth.ExpiresIn(time.Hour))
	device := client.WithToken(read.PlainText())
	device.Get("/v1/orders").AssertForbidden()
	device.Get("/v1/policy").AssertOK().AssertJSONPath("caller", false).AssertJSONPath("other", true).
		AssertJSONPath("token.scopes.0", "read").AssertJSONPath("token.last_used_at", client.Now().Format(time.RFC3339)).
		AssertJSONPath("token.expires_at", read.Token.ExpiresAt.Format(time.RFC3339))
	for _, scopes := range [][]string{nil, {}, {"orders:*"}, {"WRITE"}} {
		token := issue(t, ctx, &user, auth.WithScopes(scopes...))
		client.WithToken(token.PlainText()).PostJSON("/v1/orders", nil).AssertForbidden()
	}
	for _, scope := range []string{"admin", "*"} {
		token := issue(t, ctx, &user, auth.WithScopes("read", scope))
		client.WithToken(token.PlainText()).PostJSON("/v1/orders", nil).AssertOK()
	}

	full := client.ActingAs(&user)
	limited := full.WithScopes("read")
	limited.Get("/v1/policy").AssertOK().AssertJSONPath("caller", false).AssertJSONPath("token", nil)
	limited.PostJSON("/v1/orders", nil).AssertForbidden().
		AssertHeader("WWW-Authenticate", `Bearer error="insufficient_scope", scope="write admin"`)
	full.WithScopes().Get("/v1/orders").AssertForbidden().
		AssertHeader("WWW-Authenticate", `Bearer error="insufficient_scope", scope="read export"`)
	full.PostJSON("/v1/orders", nil).AssertOK()
	limited.ActingAs(&user).PostJSON("/v1/orders", nil).AssertOK()
	if auth.TokenCan(limited.Context(), "write") || !auth.TokenCan(limited.Context(), "read") || !auth.TokenCanFor(ctx, &user, "write") {
		t.Fatal("the test context lost its user's scopes")
	}
}

func TestCustomGuardsOwnTheirRoutes(t *testing.T) {
	o := browserAPI(true)
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		via := auth.Via(func(*web.Request) (*User, error) { return nil, nil })
		route.Get("/custom", identity).Middleware(via)
		route.Get("/optional", identity).Middleware(via.Optional())
		route.Get("/session", identity).Middleware(via.OrSession())
		route.Get("/fallback", identity).Middleware(via.Or(func(*web.Request) (*User, error) { return &User{ID: 23}, nil }))
		route.Get("/removed", identity).Middleware(via).Without(via)
	}
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	token := issue(t, client.Context(), &user, auth.WithScopes())
	client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}}).AssertRedirect("/dashboard")
	client.Get("/v1/session").AssertOK().AssertJSONPath("user.name", user.Name)
	events := eventtest.New(client)
	device := client.WithToken(token.PlainText())
	device.Get("/v1/custom").AssertUnauthorized().AssertHeaderMissing("WWW-Authenticate")
	device.Get("/v1/session").AssertUnauthorized().AssertHeaderMissing("Set-Cookie")
	device.Get("/v1/optional").AssertOK().AssertJSONPath("user", nil)
	device.Get("/v1/fallback").AssertOK().AssertJSONPath("id", "23").AssertJSONPath("token", nil).AssertJSONPath("write", true)
	events.AssertNotDispatched[auth.UserAuthenticated[User]]()
	client.AssertDatabaseHas("personal_access_tokens", db.Values{"id": token.Token.ID, "last_used_at": nil})
	device.Get("/v1/removed").AssertOK().AssertJSONPath("user.name", user.Name)
}

func TestAPIValidateUsesTheSessionUsername(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tokens   bool
		optional bool
	}{
		{name: "token guard", tokens: true},
		{name: "no guard"},
		{name: "optional request guard", tokens: true, optional: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := options()
			o.Middleware = func(m *laravel.Middleware, _ *config.Config) {
				m.Web.Append(auth.Session[User]{Username: "name"})
				m.Tokens = tc.tokens
				if tc.optional {
					m.API.Append(auth.Via(bearerTokenGuard).Optional())
				}
			}
			o.Routes.API = func(route *routing.Router, _ *config.Config) {
				route.Post("/login", func(r *web.Request) *web.Response {
					user, err := auth.Validate[User](r, r.FormValue("name"), r.FormValue("password"))
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(user.Email)
				})
			}

			client := laraveltest.New(t, o, laraveltest.RefreshDatabase).Freeze()
			user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
			client.Post("/api/login", url.Values{"name": {user.Name}, "password": {"secret"}}).AssertOK().AssertSee(user.Email)

			wrong := url.Values{"name": {user.Name}, "password": {"wrong"}}
			for range 5 {
				client.Post("/api/login", wrong).AssertUnprocessable().AssertInvalid("name")
			}
			client.Post("/api/login", wrong).AssertStatus(http.StatusTooManyRequests).AssertInvalid("name")
		})
	}
}

func TestAPITokensFollowTheUserProviderAndUserRateLimit(t *testing.T) {
	o := tokenOptions()
	o.Users = []laravel.UserProvider{laravel.Users[User](activeUsers{})}
	configure := o.Middleware
	o.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
		configure(m, cfg)
		m.API.Append(middleware.ThrottlePerMinute(1))
	}
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	ctx := client.Context()
	for _, name := range []string{"First", "Second", "Suspended"} {
		user := createUser(t, client, name, name+"@example.com", "secret")
		token := issue(t, ctx, &user)
		if name == "Suspended" {
			client.WithToken(token.PlainText()).Get("/v1/me").AssertUnauthorized()
			client.AssertDatabaseHas("personal_access_tokens", db.Values{"id": token.Token.ID, "last_used_at": nil})
			continue
		}
		client.WithToken(token.PlainText()).Get("/v1/me").AssertOK()
		client.WithToken(issue(t, ctx, &user).PlainText()).Get("/v1/me").AssertTooManyRequests()
	}
}

func TestPasswordChangesAndBrowserLogoutLeaveDeviceTokensIntact(t *testing.T) {
	o := tokenOptions()
	api := o.Routes.API
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		api(route, cfg)
		route.Post("/password", func(r *web.Request) *web.Response {
			form, err := r.Validate[changePassword]()
			if err != nil {
				return web.Fail(err)
			}
			if err := auth.UpdatePassword(r, form.Password); err != nil {
				return web.Fail(err)
			}
			if !auth.CheckPassword(r, form.Password) {
				t.Error("the token still sees the old password")
			}
			if auth.Logout(r) == nil || auth.LogoutCurrentDevice(r) == nil || auth.Login(r, auth.User[User](r), false) == nil || auth.Attempt(r, "", "", false) == nil {
				t.Error("a session operation succeeded without a session")
			}
			return identity(r)
		})
	}
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	fake := mailtest.New(client)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	phone := client.WithToken(issue(t, client.Context(), &user, auth.WithScopes("password")).PlainText())
	tablet := client.WithToken(issue(t, client.Context(), &user).PlainText())
	client.Post("/login", url.Values{"email": {user.Email}, "password": {"secret"}, "remember": {"1"}}).AssertRedirect("/dashboard")
	events := eventtest.New(client)
	phone.PostJSON("/v1/password", changePassword{"wrong", "changed"}).AssertUnprocessable().AssertInvalid("current_password")
	phone.PostJSON("/v1/password", changePassword{"secret", "changed"}).AssertOK().AssertJSONPath("write", false).AssertJSONPath("token.name", "Phone")
	events.AssertDispatchedTimes[auth.OtherDevicesLoggedOut[User]](1)
	client.Get("/dashboard").AssertRedirect("/login")
	client.Post("/login", url.Values{"email": {user.Email}, "password": {"changed"}}).AssertRedirect("/dashboard")
	client.Post("/logout", nil).AssertRedirect("/")
	client.Post("/forgot-password", url.Values{"email": {user.Email}})
	link, err := url.Parse(resetLinks(fake)[0])
	if err != nil {
		t.Fatal(err)
	}
	client.Post("/reset-password", url.Values{"email": {user.Email}, "token": {strings.TrimPrefix(link.Path, "/reset-password/")}, "password": {"reset"}}).AssertOK()
	events.AssertDispatchedTimes[auth.PasswordReset[User]](1)
	phone.DeleteJSON("/v1/current").AssertNoContent()
	phone.Get("/v1/me").AssertUnauthorized()
	tablet.Get("/v1/me").AssertOK()
}

func TestIssuedTokensKeepTheirPrefixAndSupportBigintIDs(t *testing.T) {
	client := laraveltest.New(t, tokenOptions(), laraveltest.RefreshDatabase)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	for id, plain := range map[int64]string{
		1:             "old_FTwEii7YqQm" + strings.Repeat("a", 40) + "ed3c0793",
		math.MaxInt64: "old_Ek50DDyKqks" + strings.Repeat("a", 40) + "8321b42e",
	} {
		err := db.Table("personal_access_tokens").Insert(client.Context(), db.Values{
			"id": id, "user_id": user.ID, "name": "Previous prefix", "scopes": `[]`, "created_at": client.Now(),
			"token": "979a52c2b063311fabf8933a745cfe188d315524d397c7fe6ff8cc540584226b",
		})
		if err != nil {
			t.Fatal(err)
		}
		client.WithToken(plain).Get("/v1/me").AssertOK().AssertJSONPath("token.name", "Previous prefix")
		client.WithToken("acme_" + plain[4:]).Get("/v1/me").AssertUnauthorized()
	}
}

func TestBadChecksumsAreRejectedBeforeAQueryButStorageErrorsFailTheRequest(t *testing.T) {
	o := tokenOptions()
	o.Migrations = o.Migrations[:1]
	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	plain := "old_FTwEii7YqQm" + strings.Repeat("a", 40)
	client.WithToken(plain + "ed3c0794").Get("/v1/me").AssertUnauthorized()
	client.WithToken(plain + "ed3c0793").Get("/v1/me").AssertInternalServerError().AssertHeaderMissing("WWW-Authenticate")
}

func TestAPIConfigurationRejectsMissingMiddlewareAndInvalidPrefixes(t *testing.T) {
	for want, change := range map[string]func(*laravel.Middleware){
		"append auth.Session": func(m *laravel.Middleware) { m.Web.Remove(auth.Session[User]{}) },
		"single auth.Session": func(m *laravel.Middleware) { m.Web.Append(auth.Session[User]{}) },
		"ValidateCSRFToken":   func(m *laravel.Middleware) { m.Web.Remove(middleware.ValidateCSRFToken{}) },
		"token prefix":        func(m *laravel.Middleware) { m.TokenPrefix = "invalid prefix" },
	} {
		o := browserAPI(true)
		configure := o.Middleware
		o.Middleware = func(m *laravel.Middleware, cfg *config.Config) {
			configure(m, cfg)
			change(m)
		}
		if _, err := laravel.New(o); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected a configuration error mentioning %q, got %v", want, err)
		}
	}
}

type barePackage struct {
	register func(app *laravel.Registrar)
}

func (p barePackage) Register(app *laravel.Registrar) error {
	p.register(app)
	return nil
}

func TestBareRoutesWithoutSessionsAcceptPersonalAccessTokens(t *testing.T) {
	store := session.NewMemoryStore(time.Hour)
	o := tokenOptions()
	webRoutes := o.Routes.Web
	o.Routes.Web = func(route *routing.Router, cfg *config.Config) {
		webRoutes(route, cfg)
		route.Get("/web-scoped", identity).Middleware(auth.RequireScopes("orders:read"))
	}
	apiRoutes := o.Routes.API
	o.Routes.API = func(route *routing.Router, cfg *config.Config) {
		apiRoutes(route, cfg)
		route.Post("/session", identity).Middleware(middleware.StartSession{Store: store}, auth.Authenticate{})
	}
	o.Routes.Bare = func(route *routing.Router, _ *config.Config) {
		via := auth.Via(func(*web.Request) (*User, error) { return nil, nil })
		route.Post("/rpc/user", identity).Middleware(auth.Authenticate{})
		route.Get("/events", func(*web.Request) *web.Response { return web.Text("events") }).
			Middleware(auth.Authenticate{})
		route.Get("/verified-events", func(*web.Request) *web.Response { return web.Text("events") }).
			Middleware(auth.RequireVerifiedEmail{})
		route.Post("/rpc/session", identity).Middleware(middleware.StartSession{Store: store}, auth.Authenticate{})
		route.Post("/rpc/orders", identity).Middleware(auth.RequireScopes("orders:read", "orders:create"))
		route.Post("/rpc/grouped-orders", identity).Middleware(auth.Authenticate{}, auth.RequireScopes("orders:read"))
		route.Post("/rpc/quoted", identity).Middleware(auth.RequireScopes("orders:read", `say "hi"`))
		route.Post("/rpc/custom", identity).Middleware(via, auth.RequireScopes("orders:read"))
	}
	o.Packages = append(o.Packages, barePackage{register: func(app *laravel.Registrar) {
		app.Bare(func(route *routing.Router, _ *config.Config) {
			route.Post("/pkg/mcp", identity).Middleware(auth.Authenticate{})
		})
	}})

	client := laraveltest.New(t, o, laraveltest.RefreshDatabase)
	user := createUser(t, client, "Taylor", "taylor@example.com", "secret")
	admin := issue(t, client.Context(), &user, auth.WithScopes("orders:read", "orders:create"))
	reader := issue(t, client.Context(), &user, auth.WithScopes("orders:read"))

	// Bare routes authenticate bearer tokens without starting a session.
	client.WithToken(reader.PlainText()).Post("/rpc/user", nil).AssertOK().
		AssertJSONPath("user.email", user.Email).AssertHeaderMissing("Set-Cookie")
	client.WithToken(reader.PlainText()).Post("/pkg/mcp", nil).AssertOK().
		AssertJSONPath("user.email", user.Email).AssertHeaderMissing("Set-Cookie")

	// Guests on bare token routes receive 401 + Bearer challenge, never a login redirect.
	client.Post("/rpc/user", nil).AssertUnauthorized().AssertHeader("WWW-Authenticate", "Bearer")
	client.WithHeader("Accept", "text/event-stream").Get("/events").AssertUnauthorized().
		AssertHeader("WWW-Authenticate", "Bearer")
	client.WithToken("invalid").WithHeader("Accept", "text/event-stream").Get("/events").AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer error="invalid_token"`)

	// Unverified token users on bare non-JSON routes receive 403 instead of a verification redirect.
	client.WithHeader("Accept", "text/event-stream").Get("/verified-events").AssertUnauthorized().
		AssertHeader("WWW-Authenticate", "Bearer")
	client.WithToken(reader.PlainText()).WithHeader("Accept", "text/event-stream").Get("/verified-events").
		AssertForbidden()

	// Routes that start a session ignore bearer tokens and emit no Bearer challenge.
	client.WithToken(reader.PlainText()).PostJSON("/rpc/session", nil).AssertUnauthorized().
		AssertHeaderMissing("WWW-Authenticate")
	client.WithToken(reader.PlainText()).PostJSON("/v1/session", nil).AssertUnauthorized().
		AssertHeaderMissing("WWW-Authenticate")

	// RequireScopes names required scopes in both 401 and 403 challenges and omits unnameable scopes.
	client.WithToken(admin.PlainText()).Post("/rpc/orders", nil).AssertOK()
	client.WithToken(reader.PlainText()).Post("/rpc/orders", nil).AssertForbidden().
		AssertHeader("WWW-Authenticate", `Bearer error="insufficient_scope", scope="orders:read orders:create"`)
	client.Post("/rpc/orders", nil).AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer scope="orders:read orders:create"`)
	client.WithToken("invalid").Post("/rpc/orders", nil).AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer error="invalid_token", scope="orders:read orders:create"`)
	client.Post("/rpc/grouped-orders", nil).AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer scope="orders:read"`)
	client.WithToken("invalid").Post("/rpc/grouped-orders", nil).AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer error="invalid_token", scope="orders:read"`)
	client.Post("/rpc/quoted", nil).AssertUnauthorized().AssertHeader("WWW-Authenticate", "Bearer")
	client.WithToken(reader.PlainText()).Post("/rpc/quoted", nil).AssertForbidden().
		AssertHeader("WWW-Authenticate", `Bearer error="insufficient_scope"`)

	// Custom guards and web routes emit no Bearer challenge on scope failures.
	client.WithToken(reader.PlainText()).PostJSON("/rpc/custom", nil).AssertUnauthorized().
		AssertHeaderMissing("WWW-Authenticate")
	client.ActingAs(&user).WithScopes("orders:create").PostJSON("/rpc/custom", nil).AssertForbidden().
		AssertHeaderMissing("WWW-Authenticate")
	client.ActingAs(&user).WithScopes("orders:create").Get("/web-scoped").AssertForbidden().
		AssertHeaderMissing("WWW-Authenticate")
}
