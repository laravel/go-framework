# Authentication

- [Introduction](#introduction)
- [Setting up](#setting-up)
    - [Your user type](#your-user-type)
    - [The session middleware](#the-session-middleware)
    - [Finding users yourself](#finding-users-yourself)
    - [Naming pages](#naming-pages)
- [Logging users in](#logging-users-in)
    - [Attempting a login](#attempting-a-login)
    - [Remembering users](#remembering-users)
    - [Logging in a user you already have](#logging-in-a-user-you-already-have)
    - [Handling a failed login yourself](#handling-a-failed-login-yourself)
- [Retrieving the logged-in user](#retrieving-the-logged-in-user)
- [Protecting routes](#protecting-routes)
    - [Redirecting guests](#redirecting-guests)
    - [Pages for guests only](#pages-for-guests-only)
- [Logging out](#logging-out)
    - [Logging out other devices](#logging-out-other-devices)
- [Changing a password](#changing-a-password)
- [Stateless authentication](#authenticating-requests-without-a-session)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Most web applications let their users log in, and keep some pages, such as a dashboard or account settings, for logged-in users. Laravel checks passwords, keeps users logged in with the [session](session.md) and a "remember me" cookie, [resets forgotten passwords](passwords.md), and [verifies email addresses](verification.md). Your application provides the pages and the forms. If you'd like users to log in with Google, GitHub, or Microsoft, check out the [social login guide](social-login.md).

The `auth` package finds the user for each request. Its `Session` middleware reads the user's ID from the session and loads the user, usually from your `users` table. For API clients that send a token instead of a session cookie, you may write a [request guard](#authenticating-requests-without-a-session).

Once you know who the user is, [authorization](authorization.md) decides what they may do.

<a name="setting-up"></a>
## Setting up

New applications include a `User` model, a migration for the `users` table, and the session middleware in `bootstrap/app.go`, while leaving the login, registration, and logout routes up to your application. The sections below explain each piece, in case you need to change it, such as to log users in by username instead of email.

<a name="your-user-type"></a>
### Your user type

Your user is a [model](models.md) with an `ID`, a `Password` that holds the password's [hash](hashing.md), and a `RememberToken`. Laravel reads those fields by name. The `User` model in new applications, in `models/user.go`, looks like this:

```go
package models

import "time"

type User struct {
	ID              int64      `json:"id"`
	Name            string     `json:"name"`
	Email           string     `json:"email"`
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
	Password        string     `json:"-"`
	RememberToken   *string    `json:"-"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}
```

The `json:"-"` tags keep the password hash and the remember token out of every page and JSON response that holds a user, so keep them.

The `users` table needs a `password` column and a nullable `remember_token` column. The [migration](migrations.md) in new applications creates both:

```go
package migrations

import (
	"context"

	"github.com/laravel/go-framework/schema"
)

func createUsersTable(ctx context.Context) error {
	return schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.String("email").Unique()
		table.Timestamp("email_verified_at").Nullable()
		table.String("password")
		table.RememberToken()
		table.Timestamps()
	})
}
```

<a name="the-session-middleware"></a>
### The session middleware

The `auth.Session` middleware keeps the logged-in user's ID in the session, and loads the user on each request. It needs the session, so append it to the `web` group, after `StartSession`. New applications do this in `bootstrap/app.go`:

```go
import (
	laravel "github.com/laravel/go-framework"
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/config"

	"app/models"
)

Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Web.Append(auth.Session[models.User]{})
},
```

The type parameter names your user type. Without other settings, `auth.Session` finds users in that model's table, and users log in with their email address. To log them in by another column, such as a username, set `Username`: `auth.Session[models.User]{Username: "username"}`. If you need to keep specific accounts out of your application, such as suspended users, you may [find users yourself](#finding-users-yourself).

An application has one `auth.Session` middleware, for one user type. For roles, such as administrators, store the role on your `User` and check it in an [ability](authorization.md).

<a name="finding-users-yourself"></a>
### Finding users yourself

Laravel finds the user who logs in, loads the logged-in user on each request, and stores new passwords with `auth.ModelUsers`, which reads and writes your user model's table. If you need to customize those queries, such as to keep suspended accounts from logging in, write a type that embeds `auth.ModelUsers` and replaces the methods you need. For example, if your `users` table has a nullable `suspended_at` column, this type in `models/users.go` excludes suspended accounts:

```go
package models

import (
	"context"

	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/model"
)

type Users struct {
	auth.ModelUsers[User]
}

func (Users) Find(ctx context.Context, id string) (*User, error) {
	user, err := model.Query[User]().WhereNull("suspended_at").Find(ctx, id)

	return auth.Found(&user, err)
}

func (Users) FindForLogin(ctx context.Context, email string) (*User, error) {
	user, err := model.Query[User]().WhereNull("suspended_at").Where("email", "=", email).First(ctx)

	return auth.Found(&user, err)
}
```

Then register the type in `bootstrap/app.go` with your user type as the type parameter:

```go
Users: []laravel.UserProvider{laravel.Users[models.User](models.Users{})},
```

Laravel then uses your type on every route: logins through `auth.Session`, routes authenticated by a [request guard](#authenticating-requests-without-a-session), [password resets](passwords.md), and [email verification](verification.md). A suspended user who was logged in is logged out on their next request. If your application has more than one user type, such as customers and staff, add one entry for each type that needs custom queries. Laravel refuses to start when two entries name the same type.

<a name="naming-pages"></a>
### Naming pages

Laravel sends users to a few of your pages. A guest who visits a protected page goes to your login page, and password reset emails link to your reset form. Laravel finds each of these pages by its [route name](routing.md#named-routes), so give the routes your application has these names:

| Route name | Page | Who sends users there |
| --- | --- | --- |
| `login` | The login page | [`Authenticate`](#redirecting-guests), for guests |
| `dashboard`, or else `home` | The logged-in user's home | [`RedirectIfAuthenticated`](#pages-for-guests-only), for logged-in users |
| `password.reset` | The form that sets a new password | The link in [password reset emails](passwords.md#sending-reset-links) |
| `verification.notice` | The page that asks the user to verify their email | [`EnsureEmailIsVerified`](verification.md#requiring-a-verified-email) |
| `verification.verify` | The handler that verifies the email | The link in [verification emails](verification.md#sending-verification-links) |

```go
route.Get("/login", sessions.Create).Name("login")
```

Name only the pages your application has. For example, leave out `verification.notice` and `verification.verify` if your users don't verify their email. The links in Laravel's emails fill some parameters of their routes, so the `password.reset` route needs a `{token}` parameter, and the `verification.verify` route needs `{id}` and `{hash}`. If one of these routes lacks a parameter, the application refuses to start and reports the route and the missing parameter.

<a name="logging-users-in"></a>
## Logging users in

Users log in through a form on your login page. The handler that the form posts to checks the user's email and password, then stores the user in the session, so your handlers can retrieve them on later requests.

<a name="attempting-a-login"></a>
### Attempting a login

In that handler, validate the form and pass the email and password to `auth.Attempt`. It finds the user, checks the password, and logs them in:

```go
package sessions

import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/validation"
	"github.com/laravel/go-framework/validation/rule"
	"github.com/laravel/go-framework/web"
)

type Login struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Remember bool   `json:"remember"`
}

func (Login) Rules() validation.Rules {
	return validation.Rules{
		"email":    {rule.Required, rule.Email},
		"password": {rule.Required},
	}
}

func Store(r *web.Request) *web.Response {
	var form Login
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
		return web.Fail(err)
	}

	return auth.RedirectIntended("/dashboard")
}
```

When the email or password is wrong, `Attempt` returns a [validation](validation.md) error. The browser goes back to the form with "These credentials do not match our records." on the `email` field, and a JSON client gets a `422`. If you set the middleware's `Username`, the error goes on that field instead, so give the form field the same name.

On success, `Attempt` gives the session a new ID and stores the user in it. `auth.RedirectIntended` sends the user to the page they tried to visit before [`Authenticate`](#redirecting-guests) sent them to log in, or else to the path you give it.

Laravel hashes passwords with bcrypt. When you raise `BCRYPT_ROUNDS`, `Attempt` hashes the user's password again with the new rounds the next time they log in, as [Hashing](hashing.md#determining-if-a-password-needs-to-be-rehashed) describes.

> [!NOTE]
> Throttle your login route, so an attacker can't try thousands of passwords a minute. [Rate limiting](rate-limiting.md#counting-only-some-attempts) shows a login handler that allows 5 failed attempts a minute.

<a name="remembering-users"></a>
### Remembering users

Many applications show a "remember me" checkbox on their login form. Pass the checkbox's value to `Attempt` as its last argument:

```go
if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
	return web.Fail(err)
}
```

A remembered user gets an encrypted cookie, `remember_web`, that lasts 400 days. After their session expires, the cookie logs them in again on their next visit.

<a name="logging-in-a-user-you-already-have"></a>
### Logging in a user you already have

To log in a user without checking a password, such as one who just signed up, pass them to `auth.Login`. The last argument says whether to remember them:

```go
package registrations

import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/hash"
	"github.com/laravel/go-framework/model"
	"github.com/laravel/go-framework/validation"
	"github.com/laravel/go-framework/validation/rule"
	"github.com/laravel/go-framework/web"

	"app/models"
)

type SignUp struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (SignUp) Rules() validation.Rules {
	return validation.Rules{
		"name":     {rule.Required, rule.Max(255)},
		"email":    {rule.Required, rule.Email, rule.Unique("users", "email")},
		"password": {rule.Required, rule.Min(8), hash.Password, rule.Confirmed},
	}
}

func Store(r *web.Request) *web.Response {
	var form SignUp
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	hashed, err := hash.Make(r, form.Password)
	if err != nil {
		return web.Fail(err)
	}

	user := models.User{Name: form.Name, Email: form.Email, Password: hashed}
	if err := model.Create(r, &user); err != nil {
		return web.Fail(err)
	}

	if err := auth.Login(r, &user, false); err != nil {
		return web.Fail(err)
	}

	return web.RedirectRoute("dashboard")
}
```

[Hash](hashing.md) the password before you store it, so the plain text never reaches your database. The `hash.Password` rule fails validation for a password too long to hash, so the user sees an error on the password field instead of an error page.

<a name="handling-a-failed-login-yourself"></a>
### Handling a failed login yourself

`Attempt` calls `auth.Validate`, then `auth.Login`. When you'd like to decide what a failed login does, call both functions yourself. `Validate` returns the user whose email and password match, without logging them in, or nil.

For example, say your `users` table has a nullable `suspended_at` column, which your `User` holds in a `SuspendedAt *time.Time` field. This handler, for the `Login` form [above](#attempting-a-login), logs failed attempts and tells suspended users why they can't log in:

```go
import (
	"log/slog"

	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/web"

	"app/models"
)

func Store(r *web.Request) *web.Response {
	var form Login
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	user, err := auth.Validate[models.User](r, form.Email, form.Password)
	if err != nil {
		return web.Fail(err)
	}
	if user == nil {
		slog.InfoContext(r, "failed login", "email", form.Email)

		return web.Invalid("email", "These credentials do not match our records.")
	}
	if user.SuspendedAt != nil {
		return web.Invalid("email", "This account has been suspended.")
	}

	if err := auth.Login(r, user, form.Remember); err != nil {
		return web.Fail(err)
	}

	return auth.RedirectIntended("/dashboard")
}
```

<a name="retrieving-the-logged-in-user"></a>
## Retrieving the logged-in user

Most pages need the user who's looking at them, to greet them by name or to show their own orders. In a handler, `r.User` returns the logged-in user, or nil for a guest. Name your user type in brackets:

```go
package dashboard

import (
	"github.com/laravel/go-framework/inertia"
	"github.com/laravel/go-framework/web"

	"app/models"
)

func Show(r *web.Request) *web.Response {
	user := r.User[models.User]()

	return inertia.Render("Dashboard", inertia.Props{"name": user.Name})
}
```

On a route that [`Authenticate`](#protecting-routes) protects, the user is never nil. The session middleware loads the user before your handler runs, so `r.User` returns no error.

Code below the handler reads the user from its `ctx` with `auth.User`, so it doesn't need the user as an argument:

```go
package dashboard

import (
	"context"

	"github.com/laravel/go-framework/auth"

	"app/models"
)

func greeting(ctx context.Context) string {
	if user := auth.User[models.User](ctx); user != nil {
		return "Welcome back, " + user.Name
	}

	return "Welcome"
}
```

New applications wrap this call in `models.CurrentUser`, in `models/user.go`, so code that reads the user doesn't repeat the type in brackets:

```go
func CurrentUser(ctx context.Context) *User {
	return auth.User[User](ctx)
}
```

Pass it the request in a handler, as in `models.CurrentUser(r)`, or the `ctx` of the code below it.

The dashboard's handler would call `greeting(r)`. The same call works in a [listener](events.md), where `auth.User` returns the user who dispatched the event.

A [queued job](queues.md), a command, and a scheduled task have no logged-in user, so `auth.User` panics there. Code that they share with your handlers takes the user as an argument instead, as [Business logic](structure.md#business-logic) shows, so its signature says whose behalf it acts on. For example, this job publishes a post through the same `posts.Publish` function that the post's handler calls:

```go
package jobs

import (
	"context"

	"app/models"
	"app/posts"
)

type PublishPost struct {
	Author models.User `queue:"model"`
	Post   models.Post `queue:"model"`
}

func (j PublishPost) Handle(ctx context.Context) error {
	return posts.Publish(ctx, &j.Author, &j.Post)
}
```

Here `app/posts` stands for a package of your own. `posts.Publish` checks that the author may publish the post by calling the [ability](authorization.md#checking-types-other-than-users) with them, so the check works the same in the handler and in the job.

Some code reads the logged-in user from the context rather than taking one, such as a [listener](events.md) that records who published a post in an activity log. When a job or a command runs code like that, log the user in with `auth.WithUser`. It returns a copy of the context in which the user is logged in, so `auth.User`, `auth.Check`, and `auth.Authorize` work as they do in a request:

```go
func (j PublishPost) Handle(ctx context.Context) error {
	ctx = auth.WithUser(ctx, &j.Author)

	return posts.Publish(ctx, &j.Author, &j.Post)
}
```

In a [view](templates.md), `user` returns the logged-in user, or nothing for a guest, so a layout can show the user without each handler passing it in. The `auth` and `guest` functions report whether the visitor is logged in or a guest:

```html
{{with user}}
    <span>Signed in as {{.Name}}</span>
{{else}}
    <a href="{{route "login"}}">Log in</a>
{{end}}
```

To learn more about checking the user and their abilities in a view, check out the templates guide's section on [users and abilities](templates.md#users-and-abilities).

When you only need to know whether someone is logged in, without the user, call `auth.Check`. `auth.ID` returns the logged-in user's ID as text, or `""` for a guest and for a job that hasn't called `auth.WithUser`:

```go
if auth.Check(r) {
	// The user is logged in...
}

if id := auth.ID(r); id != "" {
	// ...
}
```

Both take the context too, so they work in [middleware](middleware.md), in your Inertia middleware's `Share` function, and in the code they call.

<a name="protecting-routes"></a>
## Protecting routes

The `auth.Authenticate` middleware lets only logged-in users through. Attach it to a group of routes in your route file:

```go
package routes

import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/routing"

	"app/handlers/dashboard"
	"app/handlers/settings"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
		route.Get("/dashboard", dashboard.Show).Name("dashboard")
		route.Get("/settings", settings.Show)
	})
}
```

<a name="redirecting-guests"></a>
### Redirecting guests

`Authenticate` sends a guest to the route named [`login`](#naming-pages). If the guest was visiting a page with `GET`, `Authenticate` stores that page's URL in the session, so `auth.RedirectIntended` can send them there once they log in. A request that expects JSON, or an application without a `login` route, gets a `401` instead.

A handler or a form may also send a guest to the login page by failing with `auth.ErrUnauthenticated`.

<a name="pages-for-guests-only"></a>
### Pages for guests only

The `auth.RedirectIfAuthenticated` middleware sends logged-in users to the route named `dashboard`, or else `home`, or else `/`. Use it for pages that only guests need, such as the login page:

```go
route.Middleware(auth.RedirectIfAuthenticated{}).Group(func(route *routing.Router) {
	route.Get("/login", sessions.Create).Name("login")
	route.Post("/login", sessions.Store)
})
```

<a name="logging-out"></a>
## Logging out

To log the user out, call `auth.Logout`. It removes the session's data, gives the session a new ID and CSRF token, and logs out the user's "remember me" cookies on every device:

```go
import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/inertia"
	"github.com/laravel/go-framework/web"
)

func Destroy(r *web.Request) *web.Response {
	if err := auth.Logout(r); err != nil {
		return web.Fail(err)
	}

	inertia.ClearHistory(r)

	return web.Redirect("/")
}
```

After a logout, the browser's back button can still show pages the user saw while logged in. With [Inertia](inertia.md#history-encryption), turn on history encryption in your Inertia middleware and call `inertia.ClearHistory`, as above, so the back button can't restore those pages.

<a name="logging-out-other-devices"></a>
### Logging out other devices

A user who stayed logged in on a shared computer may want to log out there from their own device. To log the user out of their other sessions without logging out the device they're on, confirm their current password and pass it to `auth.UpdatePassword`:

```go
import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/inertia"
	"github.com/laravel/go-framework/validation"
	"github.com/laravel/go-framework/validation/rule"
	"github.com/laravel/go-framework/web"
)

type LogoutOtherDevices struct {
	Password string `json:"password"`
}

func (LogoutOtherDevices) Rules() validation.Rules {
	return validation.Rules{"password": {rule.Required, auth.CurrentPassword}}
}

func LogoutOthers(r *web.Request) *web.Response {
	var form LogoutOtherDevices
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	if err := auth.UpdatePassword(r, form.Password); err != nil {
		return web.Fail(err)
	}

	inertia.Flash(r, "status", "You're logged out on your other devices.")

	return web.Back()
}
```

The [`auth.CurrentPassword`](validation.md#current-password) rule rejects the form when the field doesn't match the logged-in user's password.

Laravel stores a signed fingerprint of the user's password hash in each session and "remember me" cookie, and checks it on every request. Bcrypt makes a new random salt each time it hashes a password, so `UpdatePassword` stores a different hash even for the same password. Laravel gives the current device the new fingerprint, so it stays logged in, while every other device's session and "remember me" cookie fails the check on its next request and is logged out.

<a name="changing-a-password"></a>
## Changing a password

To change the logged-in user's password, call `auth.UpdatePassword`. It hashes the password, stores the hash, and keeps the current device logged in. Ask for the current password too, so someone who finds the user's laptop unlocked can't take over the account:

```go
import (
	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/hash"
	"github.com/laravel/go-framework/inertia"
	"github.com/laravel/go-framework/validation"
	"github.com/laravel/go-framework/validation/rule"
	"github.com/laravel/go-framework/web"
)

type UpdatePassword struct {
	CurrentPassword string `json:"current_password"`
	Password        string `json:"password"`
}

func (UpdatePassword) Authorize(r *web.Request) error {
	return auth.Authenticated(r)
}

func (UpdatePassword) Rules() validation.Rules {
	return validation.Rules{
		"current_password": {rule.Required, auth.CurrentPassword},
		"password":         {rule.Required, rule.Min(8), hash.Password, rule.Confirmed},
	}
}

func Update(r *web.Request) *web.Response {
	var form UpdatePassword
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	if err := auth.UpdatePassword(r, form.Password); err != nil {
		return web.Fail(err)
	}

	inertia.Flash(r, "status", "Password updated.")

	return web.Back()
}
```

The form's [`Authorize`](validation.md#authorizing-the-request) method sends a guest to the login page before the form is validated, and `hash.Password` keeps passwords within what bcrypt [reads](hashing.md#password-length).

Changing a password logs the user out of every other session and "remember me" cookie, including any an attacker is using. This happens whenever the stored hash changes, even when you store it another way, such as from a command.

<a name="authenticating-requests-without-a-session"></a>
## Stateless authentication

API clients, such as mobile apps or other servers, usually authenticate each request with a bearer token, an API key header, or a signed credential instead of a session cookie. To authenticate these stateless requests, write a request guard. A request guard is a function that inspects the incoming request and returns the matching user, or `nil` when the request can't be authenticated.

Store a hash of each API token rather than the API token itself, so a leaked database doesn't leak working tokens. A SHA-256 hash is enough for a long random token, and unlike a bcrypt hash, the database can look a row up by it. For example, say your `users` table has an `api_token` column that holds the SHA-256 hash. This guard, in `handlers/apitokens/apitokens.go`, reads the API token from the `Authorization: Bearer` header:

```go
package apitokens

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/laravel/go-framework/auth"
	"github.com/laravel/go-framework/model"
	"github.com/laravel/go-framework/web"

	"app/models"
)

func User(r *web.Request) (*models.User, error) {
	token := r.BearerToken()
	if token == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(token))

	user, err := model.Query[models.User]().Where("api_token", "=", hex.EncodeToString(sum[:])).First(r)

	return auth.Found(&user, err)
}
```

To protect routes with the guard, use `auth.Via`, which runs it for each request:

```go
func API(route *routing.Router, cfg *config.Config) {
	route.Middleware(auth.Via(apitokens.User)).Get("/me", users.Me)
}
```

If the guard returns nil, the request gets what `Authenticate` gives a guest: a `401` on an API route. Otherwise, `r.User`, `auth.Can`, and the other functions return the guard's user in your handlers:

```go
func Me(r *web.Request) *web.Response {
	return web.JSON(r.User[models.User]())
}
```

A request guard needs no session, so it works on routes in the `api` group. Because there's no session there, `Attempt`, `Login`, `Logout`, and `UpdatePassword` fail on those routes. [Password resets](passwords.md) and [email verification](verification.md) work there, and find users with the [`auth.Users` type you registered](#finding-users-yourself), or with `auth.ModelUsers` if you haven't registered one.

<a name="testing"></a>
## Testing

To send a test request as a logged-in user, use `ActingAs` on the test client:

```go
package feature_test

import (
	"testing"

	"app/database/factories"
	"app/tests"
)

func TestTheDashboardGreetsTheUser(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)

	client.ActingAs(&user).Get("/dashboard").AssertOK().AssertSee("Hello, " + user.Name)
}
```

`ActingAs` works on routes that a [request guard](#authenticating-requests-without-a-session) protects too, without running the guard. To call code of your own as the user, without a request, pass it the client's context, such as `greeting(client.ActingAs(&user).Context())`.

The [`User` factory](factories.md) in new applications creates a user whose password is `password`. To test logging in itself, create a user with the factory and post their credentials to your login route. The client keeps the response's cookies, and with them the session, for its next request:

```go
import "net/url"

func TestUsersCanLogIn(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)

	client.Post("/login", url.Values{"email": {user.Email}, "password": {"password"}}).
		AssertRedirect("/dashboard").
		AssertAuthenticatedAs(&user)

	client.Get("/dashboard").AssertOK()
}
```

`AssertAuthenticated` checks that the session has a logged-in user once the request has finished, `AssertAuthenticatedAs(&user)` checks which user, by ID, and `AssertGuest` checks that it has none, such as after logging out or a failed login. To check that a login remembered the user, use `AssertCookiePresent("remember_web")`. The three authentication assertions read the session. `ActingAs` logs its user in without the session, so a request from `ActingAs` counts as a guest in these assertions unless the handler logs a user in.
