// Package hash hashes and verifies passwords with bcrypt, Argon2id, or
// Argon2i.
//
// All three are intentionally slow, and you can raise their cost as hardware
// gets faster. The application picks its driver with HASH_DRIVER, which
// defaults to bcrypt. In most applications, authentication verifies and
// upgrades password hashes for you. Call [Make] directly when you need a hash
// outside a login flow, passing the request context in a handler or the
// context of a job, listener, or command:
//
//	hashed, err := hash.Make(r, form.Password)
//	if err != nil {
//		return web.Fail(err)
//	}
//
//	if hash.Check(form.Password, user.Password) {
//		// The passwords match.
//	}
//
// Attach the [Password] validation rule to password fields so passwords longer
// than the driver hashes fail validation on the field instead of returning
// [ErrTooLong] during hashing.
//
// [Make] and [Hasher.Make] produce $2y$ bcrypt hashes, or $argon2id$ and
// $argon2i$ hashes. [Check] verifies $2y$, $2a$, $2b$, $argon2id$, and
// $argon2i$ hashes whatever the driver, so after you change the driver,
// existing hashes keep working and [NeedsRehash] reports them for an upgrade.
package hash

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/internal/scope"
	"go.laravel.com/validation"
)

// Driver identifies the algorithm that a [Hasher] hashes passwords with. The
// zero value is [Bcrypt].
type Driver int

const (
	// Bcrypt selects bcrypt, tuned by [Hasher.Rounds].
	Bcrypt Driver = iota
	// Argon2id selects Argon2id, tuned by [Hasher.Memory], [Hasher.Time],
	// and [Hasher.Threads].
	Argon2id
	// Argon2i selects Argon2i, tuned like [Argon2id].
	Argon2i
)

var driverNames = map[Driver]string{
	Bcrypt:   "bcrypt",
	Argon2id: "argon2id",
	Argon2i:  "argon2i",
}

// String returns the driver's name, such as "argon2id".
func (d Driver) String() string {
	if name, ok := driverNames[d]; ok {
		return name
	}

	return "Driver(" + strconv.Itoa(int(d)) + ")"
}

// ErrTooLong is returned by [Make] and [Hasher.Make] when a password is longer
// than [Hasher.MaxBytes] bytes. Handlers that fail with ErrTooLong respond with
// HTTP 422 Unprocessable Entity.
var ErrTooLong error = tooLong{}

type tooLong struct {
	max int
}

func (e tooLong) Error() string {
	if e.max == 0 {
		return "The password is too long."
	}

	return "The password may not be longer than " + strconv.Itoa(e.max) + " bytes."
}

func (tooLong) StatusCode() int { return http.StatusUnprocessableEntity }

// Is reports whether target is [ErrTooLong], whatever the limit.
func (tooLong) Is(target error) bool {
	_, ok := target.(tooLong)

	return ok
}

// Password is a validation rule that ensures a password is at most
// [Hasher.MaxBytes] bytes long for the application's driver: 72 bytes for
// bcrypt and 4096 bytes for Argon2. Because rule.Max counts characters and
// non-ASCII characters take multiple bytes, a password that passes rule.Max(72)
// can still exceed the bcrypt limit:
//
//	rule.Field(&f.Password, rule.Required, rule.Min(8), hash.Password, rule.Confirmed)
//
// When validation fails, Password reports "The password field must not be
// greater than 72 bytes." Call [PasswordRule.Message] to customize the message.
var Password = PasswordRule{}

// PasswordRule is the [validation.Rule] for [Password].
type PasswordRule struct {
	message string
}

// Message returns a copy of r that reports text when validation fails.
func (r PasswordRule) Message(text string) PasswordRule {
	r.message = text

	return r
}

// Validate checks that f is at most [Hasher.MaxBytes] bytes long for the
// hasher of the application in ctx, or for bcrypt when ctx carries no
// application.
func (r PasswordRule) Validate(ctx context.Context, f validation.Field) error {
	var h Hasher
	if app, ok := scope.Find[interface{ Hasher() Hasher }](ctx); ok {
		h = app.Hasher()
	}
	if len(f.String()) <= h.MaxBytes() {
		return nil
	}

	return &validation.Failure{
		Rule:    "max_bytes",
		Message: cmp.Or(r.message, "The :attribute field must not be greater than :max bytes."),
		Replace: map[string]string{"max": strconv.Itoa(h.MaxBytes())},
	}
}

// Make returns the hash of password using the driver and cost configured on the
// application in ctx. It returns [ErrTooLong] if password is longer than
// [Hasher.MaxBytes] bytes, and panics if ctx does not carry an application
// scope.
func Make(ctx context.Context, password string) (string, error) {
	return hasher(ctx, "hash.Make").Make(password)
}

// NeedsRehash reports whether hashed uses a different driver or cost than the
// application in ctx. Call it right after [Check] succeeds while you still have
// the plain-text password. It panics if ctx does not carry an application
// scope.
func NeedsRehash(ctx context.Context, hashed string) bool {
	return hasher(ctx, "hash.NeedsRehash").NeedsRehash(hashed)
}

// From returns the [Hasher] configured for the application in ctx, using its
// HASH_DRIVER, BCRYPT_ROUNDS, and ARGON_* settings. It panics if ctx does not
// carry an application scope.
func From(ctx context.Context) Hasher {
	return hasher(ctx, "hash.From")
}

func hasher(ctx context.Context, function string) Hasher {
	return scope.Get[interface{ Hasher() Hasher }](ctx, function).Hasher()
}

// Hasher hashes and verifies passwords with its [Driver]. The zero value uses
// bcrypt with the default cost factor of 12 rounds.
type Hasher struct {
	// Driver selects the algorithm, typically configured through
	// HASH_DRIVER. The zero value is [Bcrypt].
	Driver Driver
	// Rounds is the bcrypt cost factor, typically configured through
	// BCRYPT_ROUNDS. Each increment doubles the hashing time. Zero uses the
	// default of 12 rounds.
	Rounds int
	// Memory is the memory Argon2 uses, in KiB, typically configured through
	// ARGON_MEMORY. Zero uses the default of 19456 KiB (19 MiB).
	Memory int
	// Time is the number of Argon2 iterations, typically configured through
	// ARGON_TIME. Zero uses the default of 2.
	Time int
	// Threads is the Argon2 parallelism, typically configured through
	// ARGON_THREADS. Zero uses the default of 1.
	Threads int
}

// driver hashes passwords with one algorithm.
type driver interface {
	make(password string) (string, error)
	needsRehash(hashed string) bool
	maxBytes() int
}

func (h Hasher) driver() driver {
	switch h.Driver {
	case Bcrypt:
		return newBcrypt(h)
	case Argon2id:
		return newArgon2(argon2id, h)
	case Argon2i:
		return newArgon2(argon2i, h)
	}

	return unknownDriver(h.Driver)
}

// unknownDriver is a [Driver] value that names no algorithm.
type unknownDriver Driver

func (d unknownDriver) make(string) (string, error) {
	return "", fmt.Errorf("hash: the driver %s isn't supported", Driver(d))
}
func (unknownDriver) needsRehash(string) bool { return false }
func (unknownDriver) maxBytes() int           { return BcryptMaxBytes }

// MaxBytes returns the maximum length of a password that h hashes, in bytes:
// [BcryptMaxBytes] for bcrypt and [ArgonMaxBytes] for Argon2.
func (h Hasher) MaxBytes() int {
	return h.driver().maxBytes()
}

// Make returns the hash of password with h's driver: a $2y$ hash for bcrypt, or
// a $argon2id$ or $argon2i$ hash. It returns [ErrTooLong] if password is longer
// than [Hasher.MaxBytes] bytes, or an error if h's cost settings are outside
// the range its driver accepts.
func (h Hasher) Make(password string) (string, error) {
	d := h.driver()
	if len(password) > d.maxBytes() {
		return "", tooLong{max: d.maxBytes()}
	}

	return d.make(password)
}

// NeedsRehash reports whether hashed was created with another driver or other
// cost settings than h uses. Rehash the password right after [Check] succeeds
// while you still have the plain-text password.
func (h Hasher) NeedsRehash(hashed string) bool {
	return h.driver().needsRehash(hashed)
}

// Check reports whether password matches the bcrypt, Argon2id, or Argon2i hash
// in hashed. It returns false if the password does not match or if hashed is
// malformed.
func Check(password, hashed string) bool {
	switch {
	case isBcrypt(hashed):
		return checkBcrypt(password, hashed)
	case strings.HasPrefix(hashed, "$argon2id$"):
		return checkArgon2(argon2id, password, hashed)
	case strings.HasPrefix(hashed, "$argon2i$"):
		return checkArgon2(argon2i, password, hashed)
	}

	return false
}

// CheckLogin verifies password against hashed for a login attempt, where hashed
// is empty when no account matches the submitted identifier. When hashed is not
// a bcrypt or Argon2 hash, CheckLogin hashes password with h before returning
// false, so the time a real check takes doesn't reveal whether an account
// exists.
func (h Hasher) CheckLogin(password, hashed string) bool {
	if !isBcrypt(hashed) && !strings.HasPrefix(hashed, "$argon2id$") && !strings.HasPrefix(hashed, "$argon2i$") {
		_, _ = h.Make(password[:min(len(password), h.MaxBytes())])

		return false
	}

	return Check(password, hashed)
}
