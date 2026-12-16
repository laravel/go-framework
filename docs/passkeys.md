# Passkeys

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [Relying party ID and origins](#relying-party-id-and-origins)
- [Preparing your users table](#preparing-your-users-table)
- [Registering passkeys](#registering-passkeys)
    - [The browser side](#the-browser-side)
- [Logging in](#logging-in)
    - [Autofill](#autofill)
    - [When verification fails](#when-verification-fails)
- [Confirming](#confirming)
    - [Requiring a recent confirmation](#requiring-a-recent-confirmation)
- [Managing passkeys](#managing-passkeys)
- [Native and API clients](#native-and-api-clients)
- [Events](#events)
- [Testing](#testing)
    - [Faking ceremonies](#faking-ceremonies)
    - [Running real ceremonies](#running-real-ceremonies)

<a name="introduction"></a>
## Introduction

A passkey lets a user log in with their fingerprint, face, or device PIN instead of a password. Their device keeps a private key that never leaves it, and your application keeps only the matching public key, so there's no password to reuse, phish, or leak. Passkeys sync between a user's devices through providers like Apple Passwords, Google Password Manager, and 1Password, and a security key like a YubiKey works too.

The `auth/passkeys` package adds passkeys to your application using the WebAuthn standard. Each step, which WebAuthn calls a ceremony, takes two requests: the first returns options for the browser's `navigator.credentials` API, and the second checks what the browser sends back. Your routes call the package's functions for each step:

| Step | Options | Verification |
| --- | --- | --- |
| [Add a passkey to an account](#registering-passkeys) | `passkeys.RegistrationOptions` | `passkeys.Register` |
| [Log in](#logging-in) | `passkeys.LoginOptions` | `passkeys.Login` |
| [Confirm a logged-in user is present](#confirming) | `passkeys.ConfirmOptions` | `passkeys.Confirm` |

Like [social login](social-login.md), `passkeys.Login` tells you who the user is, and you log them in with [`auth.Login`](authentication.md#logging-in-a-user-you-already-have), as you would after any other login.

The options keep a one-time challenge in the [session](session.md), so add the routes to `routes/web.go`, whose routes run in the `web` middleware group. Native apps and other clients without a session can use the same functions from [API routes](#native-and-api-clients).

<a name="configuration"></a>
## Configuration

Install the package in your options in `bootstrap/app.go`:

```go
// bootstrap/app.go
import "go.laravel.com/auth/passkeys"

func Options() laravel.Options {
	return laravel.Options{
		Packages: []laravel.Package{passkeys.New()},
		// ...
	}
}
```

Passkeys work without any other settings. Laravel reads these from your `.env` file when you need to change them:

| Variable | What it sets | Default |
| --- | --- | --- |
| `PASSKEYS_RP_ID` | The domain your passkeys belong to | The host of `APP_URL` |
| `PASSKEYS_RP_NAME` | The name authenticators show for your application | `APP_NAME` |
| `PASSKEYS_ALLOWED_ORIGINS` | Other origins that may use the passkeys, separated by commas | None |
| `PASSKEYS_TIMEOUT` | How long, in seconds, the user has to finish each step | `300` |

<a name="relying-party-id-and-origins"></a>
### Relying party ID and origins

WebAuthn calls your application the relying party, and its relying party ID is the domain its passkeys belong to, like `example.com`. A passkey works on that domain and its subdomains, and nowhere else, which is what keeps a phishing site from using it. Choose it once: changing it later makes every existing passkey stop working.

By default, the relying party ID is the host of `APP_URL`, and passkeys work only on `APP_URL` itself. To let `app.example.com` and `admin.example.com` share passkeys, set the relying party ID to the domain they share and list the other origin:

```ini
APP_URL=https://app.example.com
PASSKEYS_RP_ID=example.com
PASSKEYS_ALLOWED_ORIGINS=https://admin.example.com
```

An origin is a scheme and a host, with a port if it isn't the default (`http://localhost:8000`). If an allowed origin isn't the relying party ID or one of its subdomains, browsers would refuse it, so your application doesn't start and says why. Origins of other schemes, like `android:apk-key-hash:...` for an [Android app](#native-and-api-clients), aren't checked against the relying party ID.

To change a setting in code instead, pass a function to `passkeys.New`. It runs after Laravel reads the environment:

```go
passkeys.New(func(cfg *passkeys.Config) {
	cfg.AllowedOrigins = append(cfg.AllowedOrigins, "https://admin.example.com")
}),
```

> [!NOTE]
> Browsers only offer passkeys on secure origins: `https://` URLs, and `http://localhost` for local development. An IP address like `127.0.0.1` can't be a relying party ID, so open your application at `http://localhost:8000` rather than `http://127.0.0.1:8000`.

<a name="preparing-your-users-table"></a>
## Preparing your users table

Passkeys live in a `passkeys` table of their own, one row per passkey, so a user may have several. List the package's migration in `All`, in `database/migrations/migrations.go`, after the migration that creates your users table:

```go
{Name: "2026_12_16_000000_create_passkeys_table", Run: passkeys.CreateTable},
```

Each row records the passkey's owner in `user_id`, a `bigint` that references `users.id` and deletes a user's passkeys with them. So the migration assumes your users table's `id` is a `bigint`, as `table.ID()` creates it. If your users have UUID or other keys, write a migration of your own with the same columns. It also holds the name the user gave the passkey, the credential ID and public key, the authenticator's signature counter and model, whether the passkey syncs between devices, and when the user last used it.

Next, your `User` model implements `passkeys.User` alongside `auth.Authenticatable`:

```go
// models/user.go
func (u User) PasskeyUserHandle() string  { return u.AuthIdentifier() }
func (u User) PasskeyDisplayName() string { return u.Name }
func (u User) PasskeyUsername() string    { return u.Email }
```

The user handle is what the user's devices store to identify their account, and the device sends it back when the user logs in. It must never change, may be at most 64 bytes, and shouldn't contain personal information like an email address. The user's ID meets all three. The display name and username are what the device shows when the user picks a passkey: usually their name, and their email address below it.

Users who only log in with passkeys don't need a password. To let them sign up without one, make the `password` column nullable, as described in [social login](social-login.md#preparing-your-users-table).

<a name="registering-passkeys"></a>
## Registering passkeys

A user adds a passkey to their account from a page like their security settings, so the routes require a logged-in user:

```go
// routes/web.go
route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
	route.Get("/user/passkeys/options", userpasskeys.Create)
	route.Post("/user/passkeys", userpasskeys.Store)
})
```

The first handler returns the options for the browser. `passkeys.RegistrationOptions` keeps a new challenge in the session and responds with JSON:

```go
// handlers/userpasskeys/userpasskeys.go
package userpasskeys

import (
	"go.laravel.com/auth/passkeys"
	"go.laravel.com/web"

	"app/models"
)

func Create(r *web.Request) *web.Response {
	return passkeys.RegistrationOptions(r, models.CurrentUser(r))
}
```

The options ask the device for a passkey that verifies the user, with their fingerprint, face, or PIN. They also list the user's existing passkeys, so a device that already holds one says so instead of creating a second.

The second handler passes the browser's response to `passkeys.Register`, which checks it and saves the passkey to the user's account under the name they chose:

```go
type StorePasskey struct {
	Name string `json:"name"`
}

func (f *StorePasskey) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Name, rule.Max(255)))
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[StorePasskey]()
	if err != nil {
		return web.Fail(err)
	}

	passkey, err := passkeys.Register(r, models.CurrentUser(r), form.Name)
	if err != nil {
		return web.Fail(err)
	}

	return web.Created(passkey)
}
```

When the name is empty, `Register` names the passkey after the provider that holds it, like "Apple Passwords" or "1Password", or "Passkey" when the provider is unknown. A `passkeys.Passkey` encodes as JSON with its `id`, `name`, `authenticator`, `backup_eligible`, `backed_up`, `last_used_at`, and timestamps, and never its key, so you may return it straight to your page.

If the browser's response doesn't check out, `Register` returns `passkeys.ErrInvalid`. Passed to `web.Fail`, it responds like a [failed validation](validation.md) on the `credential` field. If the user took longer than the timeout, the challenge was already used, or it was issued to another user, it returns `passkeys.ErrExpired` instead, and the user can simply try again.

<a name="the-browser-side"></a>
### The browser side

Browsers convert the options and the response to and from JSON themselves, with `PublicKeyCredential.parseCreationOptionsFromJSON`, `PublicKeyCredential.parseRequestOptionsFromJSON`, and the credential's `toJSON` method. So one small function in your frontend runs every ceremony:

```ts
// resources/js/lib/passkeys.ts
export async function passkey(optionsUrl: string, submitUrl: string, data: Record<string, unknown> = {}) {
    const { options } = await fetch(optionsUrl, { headers: { Accept: "application/json" } }).then((res) => res.json());

    const credential = "user" in options
        ? await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options) })
        : await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options) });

    return fetch(submitUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ ...data, credential: (credential as PublicKeyCredential).toJSON() }),
    });
}
```

Registering a passkey is then a single call from your settings page:

```ts
const res = await passkey("/user/passkeys/options", "/user/passkeys", { name: "MacBook" });
```

If the user cancels the browser's prompt, or their device already holds a passkey for the account, `navigator.credentials.create` throws a `DOMException` (`NotAllowedError` or `InvalidStateError`), and nothing is sent to your application.

<a name="logging-in"></a>
## Logging in

Logging in takes two routes on your guest pages:

```go
// routes/web.go
route.Middleware(auth.RedirectIfAuthenticated{}, middleware.ThrottlePerMinute(10)).Group(func(route *routing.Router) {
	route.Get("/passkeys/login/options", passkeylogin.Create)
	route.Post("/passkeys/login", passkeylogin.Store)
})
```

Each request for options stores a challenge, and each login checks a signature, so [rate limit](rate-limiting.md) both routes, as you would a password login.

`passkeys.LoginOptions` returns options that let the user pick any of their passkeys for your application, without typing their email address first. `passkeys.Login` checks the browser's response, finds the user who owns the passkey, and returns them. Then log them in:

```go
// handlers/passkeylogin/passkeylogin.go
package passkeylogin

import (
	"go.laravel.com/auth"
	"go.laravel.com/auth/passkeys"
	"go.laravel.com/web"

	"app/models"
)

func Create(r *web.Request) *web.Response {
	return passkeys.LoginOptions(r)
}

type StoreLogin struct {
	Remember bool `json:"remember"`
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[StoreLogin]()
	if err != nil {
		return web.Fail(err)
	}

	user, err := passkeys.Login[models.User](r)
	if err != nil {
		return web.Fail(err)
	}

	if err := auth.Login(r, user, form.Remember); err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{"redirect": "/dashboard"})
}
```

The handler answers with JSON rather than a redirect, because the browser posts the credential with `fetch`, which would follow a redirect itself instead of navigating. Your login page calls the [`passkey` function](#the-browser-side) when the user clicks **Log in with a passkey**, and then goes where the response says:

```ts
const remember = (document.querySelector("#remember") as HTMLInputElement).checked;
const res = await passkey("/passkeys/login/options", "/passkeys/login", { remember });
if (res.ok) {
    window.location.href = (await res.json()).redirect;
}
```

`passkeys.Login` finds the passkey's owner through your application's users, the same queries `auth.Session` uses, so a user your [`Users`](authentication.md#finding-users-yourself) leaves out, like a suspended one, can't log in with a passkey either: `Login` returns `passkeys.ErrUnknown`. Because `passkeys.Login` doesn't log anyone in, you decide what happens next, as with social login. For example, you may remember the user only if they checked **Remember me**, as above.

<a name="autofill"></a>
### Autofill

Browsers can also offer passkeys in the autofill menu of your login form's email field, so users don't need a separate button. Add `webauthn` to the field's `autocomplete` attribute:

```html
<input type="email" name="email" autocomplete="username webauthn">
```

When the login page loads, request the options and call `navigator.credentials.get` with `mediation: "conditional"`. The promise waits until the user picks a passkey from the menu, then sends it to the same route:

```ts
const { options } = await fetch("/passkeys/login/options", { headers: { Accept: "application/json" } }).then((res) => res.json());

const credential = await navigator.credentials.get({
    mediation: "conditional",
    publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options),
});
```

The challenge expires after the [timeout](#configuration), five minutes by default, so a page left open longer needs new options.

<a name="when-verification-fails"></a>
### When verification fails

`passkeys.Login` returns one of three errors. Each is a validation error on the `credential` field, so `web.Fail` responds with a `422` and a message the user can act on:

| Error | When | Message |
| --- | --- | --- |
| `passkeys.ErrExpired` | No login is pending, or the challenge expired or was already used | This passkey request expired. Please try again. |
| `passkeys.ErrUnknown` | No account has the passkey, perhaps because the user removed it, or your `Users` leaves out its owner | This passkey isn't registered. It may have been removed from your account. |
| `passkeys.ErrInvalid` | The response doesn't check out, including a response to a challenge that another session holds, and one without the user handle that identifies the account | This passkey couldn't be verified. Please try again. |

The message never says what was wrong with the response, but the error does, for your logs:

```go
user, err := passkeys.Login[models.User](r)
if errors.Is(err, passkeys.ErrInvalid) {
	slog.WarnContext(r, "Passkey login failed", "error", err)
}
```

Among the things `passkeys.Login` checks, it rejects responses from a site other than yours and responses whose device didn't verify the user.

It also checks the passkey's signature counter, which some authenticators raise each time they sign. Most passkeys that sync between devices always report `0`, and that's fine. When the counter doesn't go up, what happens depends on whether the passkey can sync:

- A passkey that can't sync, like one on a security key, lives on a single device, so a counter that went backward can mean someone copied the key. `passkeys.Login` and `passkeys.Confirm` fail with `passkeys.ErrInvalid`.
- A passkey that can sync is copied between the user's devices on purpose, and a provider that syncs a counter can report an older one from another device. Failing would lock the user out, perhaps of their only passkey, so the login succeeds. The package keeps the higher counter and dispatches a [`passkeys.SignCountRegressed`](#events) event first, which you may log or act on.

<a name="confirming"></a>
## Confirming

Before a logged-in user does something sensitive, like changing their email address or removing a passkey, you may ask them to confirm it's really them. `passkeys.ConfirmOptions` and `passkeys.Confirm` work like logging in, except they accept only the logged-in user's own passkeys:

```go
// routes/web.go
route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
	route.Inertia("/passkeys/confirm", "Auth/ConfirmPasskey").Name("passkeys.confirm")
	route.Get("/passkeys/confirm/options", passkeyconfirmation.Create)
	route.Post("/passkeys/confirm", passkeyconfirmation.Store)
})
```

```go
// handlers/passkeyconfirmation/passkeyconfirmation.go
func Create(r *web.Request) *web.Response {
	return passkeys.ConfirmOptions(r, models.CurrentUser(r))
}

func Store(r *web.Request) *web.Response {
	if err := passkeys.Confirm(r, models.CurrentUser(r)); err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{"redirect": "/settings/security"})
}
```

A passkey that belongs to anyone else fails with `passkeys.ErrUnknown`, even if it verifies. When it succeeds, `passkeys.Confirm` records the user and the time in the session. A confirmation belongs to the user who made it: if someone else logs in with the same session, they need to confirm for themselves.

<a name="requiring-a-recent-confirmation"></a>
### Requiring a recent confirmation

Add the `passkeys.RequireConfirmation` middleware to the routes that need a recent confirmation:

```go
route.Middleware(auth.Authenticate{}, passkeys.RequireConfirmation{}).Group(func(route *routing.Router) {
	route.Delete("/user/passkeys/{passkey}", userpasskeys.Destroy)
})
```

If the user hasn't confirmed in the last three hours, the middleware sends browsers to your route named `passkeys.confirm`. After they confirm, [`auth.RedirectIntended`](authentication.md#redirecting-guests) takes them back to the page they asked for. JSON requests, and applications without that route, get a `423` response instead, which your frontend may handle by showing the confirmation prompt. To change how long a confirmation lasts, set `Timeout`:

```go
passkeys.RequireConfirmation{Timeout: 15 * time.Minute}
```

To check for a recent confirmation in a handler instead, call `passkeys.Confirmed(r, 15*time.Minute)`.

Confirmations live in the session, so on routes without one, like API routes, `passkeys.Confirmed` is always false and `passkeys.RequireConfirmation` never lets a request through. A native app can still confirm: have the handler of the sensitive action call `passkeys.Confirm` itself, with the `challenge_id` from `passkeys.ConfirmOptions`, and go ahead only if it returns `nil`.

<a name="managing-passkeys"></a>
## Managing passkeys

`passkeys.For` returns a user's passkeys, oldest first, to list on their settings page:

```go
func Index(r *web.Request) *web.Response {
	list, err := passkeys.For(r, models.CurrentUser(r))
	if err != nil {
		return web.Fail(err)
	}

	return inertia.Render("Settings/Passkeys", inertia.Props{"passkeys": list})
}
```

Each `passkeys.Passkey` holds the `Name` the user gave it, `LastUsedAt`, and `BackupEligible`, which is true for a passkey that syncs between the user's devices. Its `Authenticator` method returns the name of the provider or security key that holds it, like "Google Password Manager", or an empty string when the provider doesn't say.

To remove a passkey, pass its ID to `passkeys.Delete`. It removes only a passkey of the user you pass, and returns `passkeys.ErrNotFound`, a `404`, for any other ID, so you may take the ID straight from the URL:

```go
func Destroy(r *web.Request) *web.Response {
	id, err := r.PathInt("passkey")
	if err != nil {
		return web.Fail(err)
	}

	if err := passkeys.Delete(r, models.CurrentUser(r), id); err != nil {
		return web.Fail(err)
	}

	return web.Back()
}
```

Removing a passkey from your application doesn't remove it from the user's device, which may keep offering it. Logging in with it then fails with `passkeys.ErrUnknown`, whose message explains that it was removed.

> [!WARNING]
> If passkeys are the only way your users log in, don't let them remove their last one, or they'll be locked out of their account.

<a name="native-and-api-clients"></a>
## Native and API clients

An iOS or Android app, or any client without a session cookie, may use the same functions from your [API routes](routing.md). Without a session, the options keep their challenge in your application's [cache](cache.md) for the timeout, and the response includes a `challenge_id`:

```json
{
    "options": {"challenge": "...", "rpId": "example.com", "allowCredentials": [], "userVerification": "required"},
    "challenge_id": "VT2ZYB5SQRLWKOD4KDUNXG6HXA"
}
```

The client sends the ID back next to the credential, and the challenge works once:

```json
{"credential": {"id": "...", "rawId": "...", "type": "public-key", "response": {...}}, "challenge_id": "VT2ZYB5SQRLWKOD4KDUNXG6HXA"}
```

On API routes, `passkeys.Login` returns the user just the same. Since there's no session to log them in to, issue whatever your API uses to authenticate its requests. For example, with the `api_token` column of SHA-256 hashes that the [`auth.Via` example](authentication.md#stateless-authentication) reads:

```go
// routes/api.go
route.Middleware(middleware.ThrottlePerMinute(10)).Group(func(route *routing.Router) {
	route.Get("/passkeys/login/options", passkeys.LoginOptions)
	route.Post("/passkeys/login", func(r *web.Request) *web.Response {
		user, err := passkeys.Login[models.User](r)
		if err != nil {
			return web.Fail(err)
		}

		token := rand.Text()
		sum := sha256.Sum256([]byte(token))
		if err := model.Update(r, user, db.Values{"api_token": hex.EncodeToString(sum[:])}); err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]string{"token": token})
	})
})
```

Native apps use the same passkeys as your website once the platform knows the app and the site belong together. On iOS, add your domain to the app's Associated Domains as `webcredentials:example.com` and serve `/.well-known/apple-app-site-association` from your website. On Android, serve `/.well-known/assetlinks.json` and add the app's `android:apk-key-hash:...` origin to `PASSKEYS_ALLOWED_ORIGINS`.

> [!NOTE]
> Keep the cache store shared between your servers in production, like `database` or `redis`. With the `memory` store, a challenge issued by one server can't be completed on another.

<a name="events"></a>
## Events

The package dispatches these [events](events.md). Replace `U` with your user type:

| Event | When it fires |
| --- | --- |
| `passkeys.Registered[U]` | `Register` saves a new passkey to the user's account. |
| `passkeys.Verified[U]` | `Login` or `Confirm` accepts a passkey, before your handler logs the user in. |
| `passkeys.SignCountRegressed[U]` | `Login` or `Confirm` accepts a passkey that syncs between devices even though its [signature counter](#when-verification-fails) didn't go up. It also holds the `SignCount` the device reported. |
| `passkeys.Deleted[U]` | `Delete` removes a passkey from the user's account. |

Each event holds the `User` and the `Passkey`, as it is in the table after the event's change: for `Verified`, with the new counter and `LastUsedAt`. For example, to email users when a passkey is added to their account, register a listener in `listeners/listeners.go`:

```go
laravel.Listen(func(ctx context.Context, e passkeys.Registered[models.User]) error {
	return mail.To(&e.User).Queue(ctx, mails.PasskeyAdded{Name: e.Passkey.Name})
}),
```

<a name="testing"></a>
## Testing

<a name="faking-ceremonies"></a>
### Faking ceremonies

Most tests of your login page don't need a real passkey. `passkeys.Fake` returns a context in which `passkeys.Login` returns the user you give it, `passkeys.Confirm` succeeds, and `passkeys.Register` saves a passkey, all without a browser or the request's credential:

```go
package feature_test

import (
	"context"
	"testing"

	"go.laravel.com/auth/passkeys"

	"app/database/factories"
	"app/tests"
)

func TestUsersCanLogInWithAPasskey(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)

	client.WithContext(func(ctx context.Context) context.Context {
		return passkeys.Fake(ctx, &user)
	}).PostJSON("/passkeys/login", map[string]any{}).
		AssertOK().
		AssertAuthenticatedAs(&user)
}
```

`passkeys.FakeFailed` makes the same functions fail with `passkeys.ErrInvalid`, to test how your page handles a passkey that doesn't check out:

```go
client.WithContext(passkeys.FakeFailed).
	PostJSON("/passkeys/login", map[string]any{}).
	AssertInvalid("credential")
```

<a name="running-real-ceremonies"></a>
### Running real ceremonies

To test the whole flow, the `passkeystest` package provides a software authenticator. It answers your routes' options as a browser and a passkey provider would, and creates real keys and signatures:

```go
import "go.laravel.com/auth/passkeys/passkeystest"

func TestUsersCanRegisterAPasskeyAndLogInWithIt(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)
	authenticator := passkeystest.New("http://localhost")

	options := client.ActingAs(&user).GetJSON("/user/passkeys/options").AssertOK()
	credential, err := authenticator.Register(options.Body)
	if err != nil {
		t.Fatal(err)
	}
	client.ActingAs(&user).
		PostJSON("/user/passkeys", map[string]any{"name": "Laptop", "credential": credential}).
		AssertCreated()

	options = client.GetJSON("/passkeys/login/options").AssertOK()
	credential, err = authenticator.Login(options.Body)
	if err != nil {
		t.Fatal(err)
	}
	client.PostJSON("/passkeys/login", map[string]any{"credential": credential}).
		AssertOK().
		AssertAuthenticatedAs(&user)
}
```

Pass `passkeystest.New` the origin your tests use, which is `APP_URL` in your test environment. The authenticator's fields change how it behaves: clear `UserVerified` to act like a device that didn't check the user's fingerprint, set `Origin` to act like a phishing site, or set `Algorithm` to `passkeystest.EdDSA` or `passkeystest.RS256` for other kinds of keys.
