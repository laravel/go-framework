// Package hash hashes and verifies passwords with bcrypt, Argon2i, or Argon2id.
//
// Password hashing algorithms are intentionally slow, and you can raise their
// cost parameters as hardware gets faster. In most applications, authentication
// verifies and upgrades password hashes for you. Call [Make] directly when you
// need a hash outside a login flow, passing the request context in a handler or
// the context of a job, listener, or command:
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
// than [MaxBytes] fail validation on the field when using bcrypt instead of
// returning [ErrTooLong] during hashing.
//
// [Make] and [Hasher.Make] produce $2y$ hashes for [Bcrypt], $argon2i$ PHC
// hashes for [Argon], and $argon2id$ PHC hashes for [Argon2id]. [Check]
// verifies $2y$, $2a$, $2b$, $argon2i$, and $argon2id$ hashes regardless of the
// configured driver, so switching drivers upgrades existing hashes on login.
package hash

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"go.laravel.com/internal/scope"
	"go.laravel.com/validation"
)

// Driver names a password hashing algorithm.
type Driver string

const (
	// Bcrypt hashes passwords with bcrypt ($2y$).
	Bcrypt Driver = "bcrypt"
	// Argon hashes passwords with Argon2i ($argon2i$).
	Argon Driver = "argon"
	// Argon2id hashes passwords with Argon2id ($argon2id$).
	Argon2id Driver = "argon2id"
)

// ParseDriver parses a hashing driver name: bcrypt, argon, or argon2id.
func ParseDriver(name string) (Driver, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case string(Bcrypt):
		return Bcrypt, nil
	case string(Argon):
		return Argon, nil
	case string(Argon2id):
		return Argon2id, nil
	default:
		return "", fmt.Errorf("hash: the driver `%s` isn't supported; supported drivers are bcrypt, argon, and argon2id", name)
	}
}

// MaxBytes is the maximum length of a password that bcrypt hashes, in bytes.
// Bcrypt ignores bytes after the first 72, so [Make] and [Hasher.Make] reject
// longer passwords with [ErrTooLong] when using [Bcrypt] rather than hashing
// only a prefix. Argon2 drivers do not have a 72-byte limit.
const MaxBytes = 72

const (
	// MinRounds is the lowest bcrypt cost factor accepted by [Hasher].
	MinRounds = bcrypt.MinCost
	// MaxRounds is the highest bcrypt cost factor accepted by [Hasher].
	MaxRounds = bcrypt.MaxCost
)

// ErrTooLong is returned by [Make] and [Hasher.Make] when hashing a password
// longer than [MaxBytes] bytes with [Bcrypt]. Handlers that fail with
// ErrTooLong respond with HTTP 422 Unprocessable Entity.
var ErrTooLong error = tooLong{}

type tooLong struct{}

func (tooLong) Error() string   { return "The password may not be longer than 72 bytes." }
func (tooLong) StatusCode() int { return http.StatusUnprocessableEntity }

// Password is a validation rule that ensures a password is at most [MaxBytes]
// bytes long when the application hashes passwords with [Bcrypt]. When using
// [Argon] or [Argon2id], Password accepts passwords of any length. Because
// rule.Max counts characters and non-ASCII characters take multiple bytes, a
// password that passes rule.Max(72) can still exceed the bcrypt limit:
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

// Validate checks that f is at most [MaxBytes] bytes long when the application
// in ctx uses [Bcrypt] (or when ctx has no application scope).
func (r PasswordRule) Validate(ctx context.Context, f validation.Field) error {
	if h, ok := findHasher(ctx); ok && h.driver() != Bcrypt {
		return nil
	}
	if len(f.String()) <= MaxBytes {
		return nil
	}

	return &validation.Failure{
		Rule:    "max_bytes",
		Message: cmp.Or(r.message, "The :attribute field must not be greater than :max bytes."),
		Replace: map[string]string{"max": strconv.Itoa(MaxBytes)},
	}
}

// Make returns the hash of password using the hashing driver and cost settings
// configured on the application in ctx. It returns [ErrTooLong] if the driver
// is [Bcrypt] and password is longer than [MaxBytes] bytes, and panics if ctx
// does not carry an application scope.
func Make(ctx context.Context, password string) (string, error) {
	return hasher(ctx, "hash.Make").Make(password)
}

// NeedsRehash reports whether hashed uses a different algorithm or different
// cost parameters than the application in ctx, or is not a canonical hash for
// the configured driver. Call it right after [Check] succeeds while you still
// have the plain-text password. It panics if ctx does not carry an application
// scope.
func NeedsRehash(ctx context.Context, hashed string) bool {
	return hasher(ctx, "hash.NeedsRehash").NeedsRehash(hashed)
}

// From returns the [Hasher] configured for the application in ctx. It panics if
// ctx does not carry an application scope.
func From(ctx context.Context) Hasher {
	return hasher(ctx, "hash.From")
}

func hasher(ctx context.Context, function string) Hasher {
	return scope.Get[interface{ Hasher() Hasher }](ctx, function).Hasher()
}

func findHasher(ctx context.Context) (Hasher, bool) {
	if s, ok := scope.Find[interface{ Hasher() Hasher }](ctx); ok {
		return s.Hasher(), true
	}

	return Hasher{}, false
}

// Hasher hashes and verifies passwords with bcrypt, Argon2i, or Argon2id. The
// zero value uses [Bcrypt] with the default cost factor of 12 rounds.
type Hasher struct {
	// Driver selects the hashing algorithm: [Bcrypt], [Argon], or [Argon2id].
	// Empty uses [Bcrypt].
	Driver Driver
	// Rounds is the bcrypt cost factor, typically configured through
	// BCRYPT_ROUNDS. Each increment doubles the hashing time. Zero uses the
	// default of 12 rounds.
	Rounds int
	// Memory is the Argon2 memory cost in kibibytes, typically configured
	// through ARGON_MEMORY. Zero uses the default of 65536 (64 MiB).
	Memory int
	// Time is the Argon2 iteration count, typically configured through
	// ARGON_TIME. Zero uses the default of 4.
	Time int
	// Threads is the Argon2 parallelism factor, typically configured through
	// ARGON_THREADS. Zero uses the default of 1.
	Threads int
}

func (h Hasher) driver() Driver {
	return cmp.Or(h.Driver, Bcrypt)
}

func (h Hasher) rounds() int {
	return cmp.Or(h.Rounds, 12)
}

func (h Hasher) argonMemory() int {
	return cmp.Or(h.Memory, defaultArgonMemory)
}

func (h Hasher) argonTime() int {
	return cmp.Or(h.Time, defaultArgonTime)
}

func (h Hasher) argonThreads() int {
	return cmp.Or(h.Threads, defaultArgonThreads)
}

// Validate checks that h's driver and cost parameters are valid. Zero values
// use their defaults.
func (h Hasher) Validate() error {
	switch h.driver() {
	case Bcrypt, Argon, Argon2id:
	default:
		return fmt.Errorf("hash: the driver `%s` isn't supported; supported drivers are bcrypt, argon, and argon2id", h.Driver)
	}

	rounds := h.rounds()
	if rounds < MinRounds || rounds > MaxRounds {
		return fmt.Errorf("hash: %w", bcrypt.InvalidCostError(rounds))
	}

	return validateArgon(h.argonMemory(), h.argonTime(), h.argonThreads())
}

// CanHash reports whether h can hash password without exceeding the driver's
// length limit. It returns false only for [Bcrypt] passwords longer than
// [MaxBytes] bytes.
func (h Hasher) CanHash(password string) bool {
	return h.driver() != Bcrypt || len(password) <= MaxBytes
}

// Make returns the hash of password using h's driver and cost settings. It
// returns [ErrTooLong] if the driver is [Bcrypt] and password is longer than
// [MaxBytes] bytes, or an error if h's driver or cost parameters are invalid.
func (h Hasher) Make(password string) (string, error) {
	switch driver := h.driver(); driver {
	case Bcrypt:
		if len(password) > MaxBytes {
			return "", ErrTooLong
		}

		// Go's bcrypt hashes with its default cost rather than rejecting one
		// that is too low.
		rounds := h.rounds()
		if rounds < MinRounds {
			return "", fmt.Errorf("hash: %w", bcrypt.InvalidCostError(rounds))
		}
		hashed, err := bcrypt.GenerateFromPassword([]byte(password), rounds)
		if err != nil {
			return "", fmt.Errorf("hash: %w", err)
		}

		// Go's bcrypt writes $2a$. A $2y$ hash is the same, and other
		// bcrypt libraries write and expect $2y$.
		return "$2y$" + strings.TrimPrefix(string(hashed), "$2a$"), nil
	case Argon, Argon2id:
		return makeArgon(driver, password, h.argonMemory(), h.argonTime(), h.argonThreads())
	default:
		return "", fmt.Errorf("hash: the driver `%s` isn't supported; supported drivers are bcrypt, argon, and argon2id", h.Driver)
	}
}

// NeedsRehash reports whether hashed was created with a different driver or
// different cost parameters than h uses, or is not in the canonical format for
// h's driver. Rehash the password right after [Check] succeeds while you still
// have the plain-text password.
func (h Hasher) NeedsRehash(hashed string) bool {
	switch driver := h.driver(); driver {
	case Bcrypt:
		if !strings.HasPrefix(hashed, "$2y$") {
			return true
		}
		cost, err := bcrypt.Cost([]byte(hashed))

		return err != nil || cost != h.rounds()
	case Argon, Argon2id:
		parsed, ok := parseArgon(hashed)
		if !ok {
			return true
		}

		return parsed.driver != driver ||
			int(parsed.memory) != h.argonMemory() ||
			int(parsed.time) != h.argonTime() ||
			int(parsed.threads) != h.argonThreads()
	default:
		return true
	}
}

// Check reports whether password matches hashed. It verifies $2y$, $2a$, $2b$,
// $argon2i$, and $argon2id$ hashes, and returns false if the password does not
// match, if hashed is malformed, or if an Argon2 hash exceeds the safe
// verification bounds ([MaxArgonMemory], [MaxArgonTime], [MaxArgonThreads]).
func Check(password, hashed string) bool {
	if isBcrypt(hashed) {
		return bcrypt.CompareHashAndPassword([]byte("$2a$"+hashed[4:]), []byte(password)) == nil
	}
	if strings.HasPrefix(hashed, "$argon2id$") || strings.HasPrefix(hashed, "$argon2i$") {
		return checkArgon(password, hashed)
	}

	return false
}

// CheckLogin verifies password against hashed for a login attempt, where hashed
// is empty when no account matches the submitted identifier. When hashed is not
// a supported hash, CheckLogin performs dummy work matching the cost of h's
// configured driver before returning false, so response timing does not reveal
// whether an account exists.
func (h Hasher) CheckLogin(password, hashed string) bool {
	if !isSupportedHash(hashed) {
		h.wasteTime(password)

		return false
	}

	return Check(password, hashed)
}

func (h Hasher) wasteTime(password string) {
	switch driver := h.driver(); driver {
	case Bcrypt:
		_, _ = bcrypt.GenerateFromPassword([]byte(password[:min(len(password), MaxBytes)]), h.rounds())
	case Argon, Argon2id:
		_, _ = makeArgon(driver, password, h.argonMemory(), h.argonTime(), h.argonThreads())
	}
}

func isSupportedHash(hashed string) bool {
	if isBcrypt(hashed) {
		return true
	}
	_, ok := parseArgon(hashed)

	return ok
}

func isBcrypt(hashed string) bool {
	return strings.HasPrefix(hashed, "$2y$") || strings.HasPrefix(hashed, "$2b$") || strings.HasPrefix(hashed, "$2a$")
}
