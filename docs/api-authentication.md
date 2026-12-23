# API Authentication

- [Introduction](#introduction)
- [Getting started](#getting-started)
    - [The tokens table](#the-tokens-table)
- [Issuing tokens](#issuing-tokens)
    - [Token scopes](#token-scopes)
    - [Token expiration](#token-expiration)
- [Protecting routes](#protecting-routes)
    - [Checking scopes](#checking-scopes)
- [Revoking tokens](#revoking-tokens)
    - [Pruning expired tokens](#pruning-expired-tokens)
- [Authenticating mobile apps](#authenticating-mobile-apps)
    - [Logging out](#logging-out)
- [Authenticating single-page apps](#authenticating-single-page-apps)
    - [Logging in and CSRF protection](#logging-in-and-csrf-protection)
    - [Sharing a session across subdomains](#sharing-a-session-across-subdomains)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Laravel lets you authenticate requests to your API with personal access tokens or your application's session cookie. For example, a customer might want to download their orders each night. From their account settings, they can create a token that lets a script read orders without giving it permission to place new ones. When they no longer need the script, they can revoke its token without signing out of your mobile app.

If you're building a [single-page app](#authenticating-single-page-apps) of your own, we recommend using Laravel's session authentication. Your frontend can call the same API as the script without storing a token in the browser. Both clients use your existing [user provider](authentication.md#finding-users-yourself) and `auth.Authenticate` middleware.

<a name="getting-started"></a>
## Getting started

To accept personal access tokens on routes in `routes/api.go`, set `m.Tokens` in the `Middleware` function in `bootstrap/app.go`. Keep the `auth.Session` middleware that new applications already register. It tells Laravel which user model owns the tokens:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Web.Append(auth.Session[models.User]{})
	m.Tokens = &auth.TokenConfig{Prefix: "acme_"}

	// ...
},
```

The prefix lets you configure a secret scanner to recognize tokens accidentally committed to a repository. Changing it only affects new tokens. If you don't need a prefix, use `&auth.TokenConfig{}`.

<a name="the-tokens-table"></a>
### The tokens table

Laravel stores a hash of each token in the `personal_access_tokens` table. To create the table, generate a [migration](migrations.md):

```shell
laravel make:migration create_personal_access_tokens_table
```

If your `users` table has an integer primary key, replace the generated function's body with a call to `auth.CreateTokensTable`. Import `go.laravel.com/auth` in place of `go.laravel.com/schema`:

```go
func createPersonalAccessTokensTable(ctx context.Context) error {
	return auth.CreateTokensTable(ctx)
}
```

If you use a different table or key type, define the columns yourself so `user_id` matches your users' primary key. For example, if your users live in an `accounts` table with UUID keys, keep the `schema` import and use this migration instead:

```go
func createPersonalAccessTokensTable(ctx context.Context) error {
	return schema.Create(ctx, "personal_access_tokens", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignUUID("user_id").Index().References("accounts", "id").CascadeOnDelete()
		table.String("name")
		table.Char("token").Length(64)
		table.Text("scopes")
		table.Timestamp("created_at")
		table.Timestamp("last_used_at").Nullable()
		table.Timestamp("expires_at").Nullable().Index()
	})
}
```

Once you've defined the migration, run `laravel migrate`.

<a name="issuing-tokens"></a>
## Issuing tokens

To let a user create a token from their account settings, register a route in `routes/web.go`. Protect it with `auth.Authenticate` so the user must sign in through the browser. A bearer token alone can't be used to create another token on this route:

```go
route.Middleware(auth.Authenticate{}).Post("/tokens", tokens.Store)
```

In your handler, pass the signed-in user and a name they'll recognize to `auth.CreateToken`. For example, if you're using Inertia, you may [flash](inertia.md#flash-data) the plain text token to the next page so the user can copy it:

```go
func Store(r *web.Request) *web.Response {
	form, err := r.Validate[CreateToken]()
	if err != nil {
		return web.Fail(err)
	}

	token, err := auth.CreateToken(r, models.CurrentUser(r), form.Name,
		auth.WithScopes(form.Scopes...),
	)
	if err != nil {
		return web.Fail(err)
	}

	inertia.Flash(r, "plain_text_token", token.PlainText())
	return web.Back()
}
```

Show the token once. Inertia keeps flash data out of the browser's history, and Laravel can't retrieve the plain text token from its hash later. `auth.CreateToken` returns an `*auth.NewAccessToken`. Its `Token` field contains the `auth.PersonalAccessToken` record, which you may display on the settings page.

<a name="token-scopes"></a>
### Token scopes

A scope is a name your application gives an action, such as `orders:read`. By default, `auth.CreateToken` grants every scope. To let users choose which actions a token may perform, display the available scopes as checkboxes and pass the selected names to `auth.WithScopes` as we did above.

Before issuing the token, validate the submitted scopes against the ones you're willing to grant. For example, the `CreateToken` form in `handlers/tokens` might allow three scopes:

```go
type CreateToken struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}

func (f *CreateToken) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(255)),
		rule.Field(&f.Scopes, rule.Required, rule.Min(1),
			rule.Each(rule.Required, rule.Distinct,
				rule.In("orders:read", "orders:create", "orders:delete"))),
	)
}
```

Passing `auth.WithScopes()` without any names grants no scopes. The special scope `"*"` grants every scope. All other names match exactly, so `orders:*` doesn't grant `orders:read`.

<a name="token-expiration"></a>
### Token expiration

By default, tokens work until you revoke them, even if the user logs out, changes their password, or resets it. To give a temporary integration access for 30 days, pass `auth.ExpiresIn` when you issue the token. You may also issue tokens outside an HTTP request, such as in a command:

```go
func ImportToken(ctx context.Context, user *models.User) (*auth.NewAccessToken, error) {
	return auth.CreateToken(ctx, user, "Trial import",
		auth.WithScopes("orders:create"),
		auth.ExpiresIn(30*24*time.Hour),
	)
}
```

<a name="protecting-routes"></a>
## Protecting routes

To require authentication, add `auth.Authenticate{}` to your routes in `routes/api.go`. Laravel adds the `/api` prefix, so clients may now retrieve their orders at `/api/orders`:

```go
route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
	route.Get("/orders", orders.Index).
		Middleware(auth.RequireScopes("orders:read"))
	route.Post("/orders", orders.Store).
		Middleware(auth.RequireAnyScope("orders:create", "orders:admin"))
	route.Delete("/tokens/current", devices.Destroy)
})
```

The client sends the plain text token in the `Authorization` header with each request over HTTPS:

```http
Authorization: Bearer <token>
```

Laravel asks your user provider for the token's owner. Your handler can retrieve the user with `models.CurrentUser(r)` or `r.User[models.User]()`, and code below the handler can call `auth.User[models.User](ctx)`. Even on a public API route, these functions return the user if a valid token was sent, or `nil` for a guest.

When a protected route returns `401`, check the `WWW-Authenticate` header. `Bearer` asks the client to send a token. `Bearer error="invalid_token"` means the token was invalid, expired, or revoked. Ask the user for a new token before retrying.

<a name="checking-scopes"></a>
### Checking scopes

`auth.RequireScopes` requires every scope you list, while `auth.RequireAnyScope` requires at least one. Both middleware reject guests and return a `403` response if the token lacks the required scopes.

You may also check a scope in a handler with `auth.TokenCan(r, "orders:create")`. To check a scope in a [policy](authorization.md), pass the user to `auth.TokenCanFor`. For example, a token with `orders:update` should only allow the user to update their own orders:

```go
func UpdateOrder(order *Order) auth.Ability[models.User] {
	return func(ctx context.Context, user *models.User) error {
		return auth.Allow(user.ID == order.UserID && auth.TokenCanFor(ctx, user, "orders:update"))
	}
}
```

Users signed in through the session pass every scope check, so you can use this policy on your web routes too. The policy still checks ownership. If you use `auth.AuthorizeFor` to check what another user may do, the caller's token doesn't restrict that user.

<a name="revoking-tokens"></a>
## Revoking tokens

To show a user which devices still have access to their account, call `auth.Tokens(r, models.CurrentUser(r))` in your settings handler. It returns a slice of `auth.PersonalAccessToken` records and an error. Each record includes the ID, name, scopes, and creation, last use, and expiration times. Laravel updates `LastUsedAt` at most once a minute. You may pass these records to an Inertia page or JSON response without exposing credentials or hashes.

To revoke one token, look it up through the signed-in user. For example, here's a handler for a protected `DELETE /tokens/{id}` route in `routes/web.go`:

```go
func Destroy(r *web.Request) *web.Response {
	id, err := r.PathInt("id")
	if err != nil {
		return web.Fail(err)
	}

	token, err := auth.FindToken(r, models.CurrentUser(r), id)
	if err != nil {
		return web.Fail(err)
	}
	if token == nil {
		return web.Abort(404)
	}

	if err := token.Revoke(r); err != nil {
		return web.Fail(err)
	}
	return web.Back()
}
```

If the ID belongs to another user, `auth.FindToken` returns `nil, nil` and the handler returns `404`. To revoke every token belonging to the user, call `auth.RevokeAllTokens(r, models.CurrentUser(r))`. It returns the number of tokens deleted and an error.

<a name="pruning-expired-tokens"></a>
### Pruning expired tokens

Expired tokens stop working immediately, but they remain in your database until you delete them. The `auth:prune-tokens` command deletes tokens that expired more than 24 hours ago. You may change the retention period with `--hours`, or use `--hours=0` to delete all tokens past their expiration time:

```shell
laravel auth:prune-tokens --hours=48
```

To prune tokens each day, [schedule the command](scheduling.md) in the `Schedule` function in `commands/schedule.go`:

```go
s.Command("auth:prune-tokens").Daily()
```

<a name="authenticating-mobile-apps"></a>
## Authenticating mobile apps

Instead of asking users to copy a token to their phone, you may let them sign in with their email address and password. Register a [rate-limited](rate-limiting.md) route in `routes/api.go` outside the group protected by `auth.Authenticate`:

```go
route.Post("/tokens", devices.Store).Middleware(middleware.ThrottlePerMinute(5))
```

Have the app send a device name the user will recognize, such as "Taylor's iPhone". In `handlers/devices`, use `auth.Validate` to check the credentials without logging the user into a session:

```go
type Login struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	DeviceName string `json:"device_name"`
}

func (f *Login) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Password, rule.Required),
		rule.Field(&f.DeviceName, rule.Required, rule.Max(255)),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[Login]()
	if err != nil {
		return web.Fail(err)
	}

	user, err := auth.Validate[models.User](r, form.Email, form.Password)
	if err != nil {
		return web.Fail(err)
	}
	if user == nil {
		return web.Invalid("email", "These credentials do not match our records.")
	}

	token, err := auth.CreateToken(r, user, form.DeviceName)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]string{"token": token.PlainText()})
}
```

Incorrect credentials result in a `422` response with the validation error on `email`. Otherwise, the app should save the token in the device's secure storage and send it as a [bearer token](#protecting-routes) on subsequent requests.

<a name="logging-out"></a>
### Logging out

When a user signs out on their phone, revoke only that device's token. In the `devices.Destroy` handler for `DELETE /api/tokens/current`, use `auth.CurrentToken` to retrieve the token that authenticated the request:

```go
func Destroy(r *web.Request) *web.Response {
	token := auth.CurrentToken(r)
	if token == nil {
		return web.Abort(401)
	}
	if err := token.Revoke(r); err != nil {
		return web.Fail(err)
	}
	return web.NoContent()
}
```

The phone can now discard its copy. `auth.CurrentToken` returns `nil` for a browser session. To sign out of the browser, use `auth.Logout` on a web route.

<a name="authenticating-single-page-apps"></a>
## Authenticating single-page apps

If you're building a single-page app that calls your Laravel API, you can use the same login and logout handlers as your web pages. To let API routes recognize the browser's session cookie, set `m.StatefulAPI` in `bootstrap/app.go`. If only your own frontend calls the API, you don't need to enable tokens or create the tokens table:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Web.Append(auth.Session[models.User]{})
	m.StatefulAPI = true

	// ...
},
```

Laravel applies your web session and [CSRF protection](csrf.md) to API requests that carry a session or remember cookie. A request without either cookie stays stateless. Laravel ignores cookies on cross-site requests and whenever an `Authorization` header is present, even if the token is invalid. You may enable both `m.StatefulAPI` and `m.Tokens` on the same API.

<a name="logging-in-and-csrf-protection"></a>
### Logging in and CSRF protection

If Laravel serves your frontend on a web route, the browser already has an `XSRF-TOKEN` cookie. If your frontend is served separately, give it a way to request the cookie before logging in. Register a route in `routes/web.go` that returns an empty response:

```go
route.Get("/csrf-cookie", func(*web.Request) *web.Response {
	return web.NoContent()
})
```

Include cookies with each request. Before each write, read the current `XSRF-TOKEN` cookie, URL-decode it, and send it in the `X-XSRF-TOKEN` header. For example, your login form might submit its email and password using `fetch`:

```js
const api = 'https://api.example.com';

await fetch(`${api}/csrf-cookie`, { credentials: 'include' });

function csrfToken() {
	const cookie = document.cookie.split('; ').find(value => value.startsWith('XSRF-TOKEN='));
	return decodeURIComponent(cookie.slice('XSRF-TOKEN='.length));
}

const response = await fetch(`${api}/login`, {
	method: 'POST',
	credentials: 'include',
	headers: {
		'Accept': 'application/json',
		'Content-Type': 'application/json',
		'X-XSRF-TOKEN': csrfToken(),
	},
	body: JSON.stringify({ email, password }),
});
```

Login rotates the CSRF token, so read the cookie again before your next write. If the session expires, a protected API route returns `401` instead of redirecting. Send the user back to your login page. A CSRF mismatch returns `403` with an `X-CSRF-Error: token-mismatch` header.

<a name="sharing-a-session-across-subdomains"></a>
### Sharing a session across subdomains

If the frontend and API share an origin, leave `SESSION_DOMAIN` unset. If `app.example.com` calls `api.example.com`, set `SESSION_DOMAIN=.example.com` in `.env`. In `bootstrap/app.go`, configure [CORS](routing.md#cors) to allow credentials from the exact frontend origin. Include your login, logout, and CSRF cookie routes as well as your API paths:

```go
m.Replace(middleware.HandleCORS{
	Paths:            []string{"api/*", "csrf-cookie", "login", "logout"},
	AllowedOrigins:   []string{"https://app.example.com"},
	AllowCredentials: true,
})
```

> [!WARNING]
> Only share a cookie across subdomains you control. Every matching host receives the session cookie. On shared hosting, use a domain you own or serve your frontend and API on the same host.

<a name="testing"></a>
## Testing

To test which routes a token may call, chain `WithScopes` after `ActingAs` in a [feature test](testing.md#acting-as-a-user). For example, a read-only token should let the user list orders but prevent them from placing an order:

```go
func TestReadOnlyAccess(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)
	reader := client.ActingAs(&user).WithScopes("orders:read")

	reader.GetJSON("/api/orders").AssertOK()
	reader.PostJSON("/api/orders", nil).AssertForbidden()
}
```

`ActingAs` alone grants every scope. `WithScopes` limits the user on requests and in `reader.Context()` without creating a token. To test a route that needs the token itself, issue one and send it with `WithToken`:

```go
func TestLoggingOutOfOneDevice(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)
	token, err := auth.CreateToken(client.Context(), &user, "Phone")
	if err != nil {
		t.Fatal(err)
	}

	phone := client.WithToken(token.PlainText())
	phone.DeleteJSON("/api/tokens/current").AssertNoContent()
	phone.GetJSON("/api/orders").AssertUnauthorized()
}
```
