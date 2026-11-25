// Package hash hashes passwords with bcrypt.
//
// Store a hash of each user's password, never the password itself. [Make]
// hashes with the rounds that the application's BCRYPT_ROUNDS sets, from
// the request in a handler, or the ctx of a job, listener, or command:
//
//	hashed, err := hash.Make(r, form.Password)
//
//	if hash.Check(form.Password, user.Password) {
//		// The passwords match...
//	}
//
// Give password fields the [Password] rule, so a password too long to hash
// fails validation on its field.
//
// Hashes use bcrypt's $2y$ format. [Check] also verifies $2a$ and $2b$
// hashes.
package hash

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"go.laravel.com/internal/scope"
	"go.laravel.com/validation"
)

// MaxBytes is the longest password bcrypt hashes. It ignores the bytes
// after the first 72, so [Hasher.Make] refuses a longer password rather than
// hash only part of it.
const MaxBytes = 72

// MinRounds and MaxRounds bound bcrypt's rounds.
const (
	MinRounds = bcrypt.MinCost
	MaxRounds = bcrypt.MaxCost
)

// ErrTooLong is the error of a password longer than [MaxBytes]. It
// responds with a 422.
var ErrTooLong error = tooLong{}

type tooLong struct{}

func (tooLong) Error() string   { return "The password may not be longer than 72 bytes." }
func (tooLong) StatusCode() int { return http.StatusUnprocessableEntity }

// Password is the rule for a password field that [Make] hashes: the
// password may be at most [MaxBytes] long. rule.Max counts characters, and
// a character outside ASCII takes more than one byte, so a password that
// passes rule.Max(72) may still be too long to hash:
//
//	"password": {rule.Required, rule.Min(8), hash.Password, rule.Confirmed},
//
// It fails with "The password field must not be greater than 72 bytes.",
// which [validation.Messages] may replace under the max_bytes rule.
var Password validation.Rule = password{}

type password struct{}

func (password) Validate(_ context.Context, f validation.Field) error {
	if len(f.String()) <= MaxBytes {
		return nil
	}

	return &validation.Failure{
		Rule:    "max_bytes",
		Message: "The :attribute field must not be greater than :max bytes.",
		Replace: map[string]string{"max": strconv.Itoa(MaxBytes)},
	}
}

// Make returns the bcrypt hash of password, made with the rounds of the
// application that ctx carries, as [Hasher.Make] makes it. It panics when
// ctx doesn't carry the application.
func Make(ctx context.Context, password string) (string, error) {
	return hasher(ctx, "hash.Make").Make(password)
}

// NeedsRehash reports whether hashed was made with other rounds than the
// application that ctx carries uses, as [Hasher.NeedsRehash] does. It
// panics when ctx doesn't carry the application.
func NeedsRehash(ctx context.Context, hashed string) bool {
	return hasher(ctx, "hash.NeedsRehash").NeedsRehash(hashed)
}

// From returns the hasher of the application that ctx carries, with its
// BCRYPT_ROUNDS. It panics when ctx doesn't carry the application.
func From(ctx context.Context) Hasher {
	return hasher(ctx, "hash.From")
}

// hasher returns the hasher of the application that ctx carries. function
// names the exported function that needed it, for the panic.
func hasher(ctx context.Context, function string) Hasher {
	return scope.Get[interface{ Hasher() Hasher }](ctx, function).Hasher()
}

// A Hasher hashes passwords with bcrypt. Its zero value uses the default of
// 12 rounds.
type Hasher struct {
	// Rounds is bcrypt's work factor, from BCRYPT_ROUNDS. Each extra round
	// doubles the time a hash takes. Zero means 12.
	Rounds int
}

// rounds returns the hasher's rounds, or the default.
func (h Hasher) rounds() int {
	if h.Rounds == 0 {
		return 12
	}

	return h.Rounds
}

// Make returns the bcrypt hash of password. A password longer than
// [MaxBytes] is [ErrTooLong]. Bcrypt is slow on purpose, so Make takes about
// a quarter of a second with the default rounds.
func (h Hasher) Make(password string) (string, error) {
	if len(password) > MaxBytes {
		return "", ErrTooLong
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(password), h.rounds())
	if err != nil {
		return "", fmt.Errorf("hash: %w", err)
	}

	// Go's bcrypt writes $2a$. A $2y$ hash is the same, and other
	// bcrypt libraries write and expect $2y$.
	return "$2y$" + strings.TrimPrefix(string(hashed), "$2a$"), nil
}

// NeedsRehash reports whether hashed was made with other rounds than h
// uses, or isn't a $2y$ hash. Hash the password again right after [Check]
// accepts it, while you still have the plain text.
func (h Hasher) NeedsRehash(hashed string) bool {
	if !strings.HasPrefix(hashed, "$2y$") {
		return true
	}
	cost, err := bcrypt.Cost([]byte(hashed))

	return err != nil || cost != h.rounds()
}

// Check reports whether password matches hashed. It returns false for a
// wrong password and for a hash it can't read.
func Check(password, hashed string) bool {
	return isBcrypt(hashed) && bcrypt.CompareHashAndPassword([]byte("$2a$"+hashed[4:]), []byte(password)) == nil
}

// CheckLogin is [Check] for a login, where hashed is "" when no user has the
// login. It takes as long either way, so the time a login takes doesn't
// tell whether the account exists.
func (h Hasher) CheckLogin(password, hashed string) bool {
	if !isBcrypt(hashed) {
		h.wasteTime(password)

		return false
	}

	return Check(password, hashed)
}

// wasteTime hashes password, for as long as checking a real hash takes.
func (h Hasher) wasteTime(password string) {
	_, _ = bcrypt.GenerateFromPassword([]byte(password[:min(len(password), MaxBytes)]), h.rounds())
}

func isBcrypt(hashed string) bool {
	return strings.HasPrefix(hashed, "$2y$") || strings.HasPrefix(hashed, "$2b$") || strings.HasPrefix(hashed, "$2a$")
}
