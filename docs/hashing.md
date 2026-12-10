# Hashing

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [Choosing a driver](#choosing-a-driver)
    - [Bcrypt](#bcrypt)
    - [Argon2](#argon2)
- [Basic usage](#basic-usage)
    - [Hashing passwords](#hashing-passwords)
    - [Storing hashes](#storing-hashes)
    - [Verifying that a password matches a hash](#verifying-that-a-password-matches-a-hash)
    - [Determining if a password needs to be rehashed](#determining-if-a-password-needs-to-be-rehashed)

<a name="introduction"></a>
## Introduction

The `hash` package hashes your users' passwords with bcrypt, Argon2id, or Argon2i. Each is a great choice for passwords because you can tune how long a hash takes, and raise it as hardware gets faster. Slow is good when hashing passwords: the longer each guess takes, the longer an attacker needs to crack a stolen hash.

In most applications, you won't need to call the `hash` package often. [Authentication](authentication.md) checks password hashes when users log in, upgrades them automatically, and hashes new passwords when users change them. Call `hash.Make` yourself when you create a user, such as in a sign-up handler or a seeder.

<a name="configuration"></a>
## Configuration

<a name="choosing-a-driver"></a>
### Choosing a driver

By default, Laravel hashes passwords with bcrypt, which is fine for most applications. You may pick another driver with `HASH_DRIVER`: `bcrypt`, `argon2id`, or `argon2i` (`argon` works too, as in other Laravel applications). Argon2id is the algorithm [OWASP](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html) recommends first:

```ini
HASH_DRIVER=argon2id
```

You may change the driver at any time. Hashes made by the old driver keep working, and each one is [replaced](#determining-if-a-password-needs-to-be-rehashed) with a hash from the new driver the next time its user logs in. Laravel reads and writes the same hash formats as PHP's `password_hash`, so an application in another language can share the users table.

Tests that use [`laraveltest.New`](testing.md#configuring-your-tests), as the tests in new applications do, automatically hash with a low cost to stay fast: 4 rounds of bcrypt, or 1 MiB and 1 iteration of Argon2.

<a name="bcrypt"></a>
### Bcrypt

Bcrypt hashes with 12 rounds unless you change the work factor with `BCRYPT_ROUNDS`, from 4 to 31. Each extra round doubles the time a hash takes:

```ini
BCRYPT_ROUNDS=12
```

<a name="argon2"></a>
### Argon2

The `argon2id` and `argon2i` drivers take three settings. Their defaults are the ones OWASP recommends:

```ini
ARGON_MEMORY=19456
ARGON_TIME=2
ARGON_THREADS=1
```

`ARGON_MEMORY` is the memory each hash uses, in KiB, and must be at least 8 KiB for each thread. `ARGON_TIME` is the number of passes over that memory, and `ARGON_THREADS` the number of threads, from 1 to 255. Raising the memory or the passes makes each hash slower, and costs an attacker more. Some PHP builds only accept 1 thread, so keep `ARGON_THREADS=1` if a PHP application reads your hashes.

<a name="basic-usage"></a>
## Basic usage

<a name="hashing-passwords"></a>
### Hashing passwords

You may hash a password by calling `hash.Make` with the context and the password. It hashes with the driver and settings you [configured](#configuration), and returns the hash to store in your users table. This sign-up handler hashes the password from its form and creates the user:

```go
package registrations

import (
	"go.laravel.com/hash"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type SignUp struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (f *SignUp) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(255)),
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Password, rule.Required, rule.Min(8), hash.Password, rule.Confirmed),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[SignUp]()
	if err != nil {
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

	return web.Redirect("/login")
}
```

A handler passes `r`. A [seeder](seeding.md), a [command](console.md), or a [queued job](queues.md) passes the `ctx` it received: `hash.Make(ctx, "password")`.

<a name="password-length"></a>
#### Password length

Bcrypt uses only the first 72 bytes of a password, so with bcrypt, `Make` refuses a longer one with `hash.ErrTooLong`, which responds with a `422` error page rather than sending the user back to the form. Argon2 reads the whole password, and the Argon2 drivers refuse passwords longer than 4096 bytes, so that an attacker can't perform denial-of-service (DoS) attacks making your server hash huge passwords. `Hasher.MaxBytes` returns a driver's limit.

Give your password fields the `hash.Password` rule, as the sign-up form above does. It checks the password against your driver's limit, so a long password fails validation instead, and the user sees "The password field must not be greater than 72 bytes." on the password field (or 4096 bytes with Argon2).

With bcrypt, `rule.Max(72)` isn't enough, because it counts characters, and a character outside ASCII takes more than one byte. For example, a passphrase of 25 Japanese characters passes `rule.Max(72)`, but it takes 75 bytes.

<a name="storing-hashes"></a>
### Storing hashes

Store a hash in a `string` field of your user model, and tag the field `json:"-"`. The `User` model in new applications, in `models/user.go`, already does. Here it is with its other fields left out:

```go
package models

type User struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"-"`
}
```

The `json:"-"` tag keeps the hash out of every Inertia page and JSON response that includes the user. Without it, those responses would send the user's password hash to the browser, so keep the tag on any field that holds a hash.

<a name="verifying-that-a-password-matches-a-hash"></a>
### Verifying that a password matches a hash

`hash.Check` verifies that a plain-text password, such as the one from your form, matches the user's stored hash. It reads bcrypt, Argon2id, and Argon2i hashes whatever your driver, and returns `false` for a wrong password, and for a hash it can't read:

```go
import "go.laravel.com/hash"

if hash.Check(form.Password, user.Password) {
	// The passwords match...
}
```

To log a user in, use [`auth.Attempt`](authentication.md#attempting-a-login) instead. It checks the password for you, and takes as long to fail whether or not the account exists.

<a name="determining-if-a-password-needs-to-be-rehashed"></a>
### Determining if a password needs to be rehashed

When you change `HASH_DRIVER` or raise the cost, like `BCRYPT_ROUNDS` or `ARGON_MEMORY`, the hashes already in your database keep their old driver and cost. `hash.NeedsRehash` returns `true` for a hash made with another driver or settings than your current ones. Hash the password again right after `Check` accepts it, while you still have the plain text:

```go
import (
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/model"
	"go.laravel.com/web"
)

if hash.Check(form.Password, user.Password) {
	if hash.NeedsRehash(r, user.Password) {
		hashed, err := hash.Make(r, form.Password)
		if err != nil {
			return web.Fail(err)
		}

		if err := model.Update(r, &user, db.Values{"password": hashed}); err != nil {
			return web.Fail(err)
		}
	}

	// Log the user in...
}
```

`auth.Attempt` does this for you, so after you change the driver or raise the cost, each user's hash upgrades the next time they log in. A new hash also logs the user out of their [other devices](authentication.md#changing-a-password), so changing the hashing settings logs each user out of their other devices once.
