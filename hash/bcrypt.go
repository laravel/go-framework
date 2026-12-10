package hash

import (
	"cmp"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// BcryptMaxBytes is the maximum length of a password that bcrypt hashes, in
// bytes. Bcrypt ignores bytes after the first 72, so [Hasher.Make] rejects
// longer passwords with [ErrTooLong] rather than hashing only a prefix.
const BcryptMaxBytes = 72

const (
	// MinRounds is the lowest bcrypt cost factor accepted by [Hasher].
	MinRounds = bcrypt.MinCost
	// MaxRounds is the highest bcrypt cost factor accepted by [Hasher].
	MaxRounds = bcrypt.MaxCost
)

// bcryptDriver hashes passwords with bcrypt in $2y$ format.
type bcryptDriver struct {
	rounds int
}

func newBcrypt(h Hasher) bcryptDriver {
	return bcryptDriver{rounds: cmp.Or(h.Rounds, 12)}
}

func (bcryptDriver) maxBytes() int { return BcryptMaxBytes }

func (b bcryptDriver) make(password string) (string, error) {
	// Go's bcrypt hashes with its default cost rather than rejecting one
	// that is too low.
	if b.rounds < MinRounds {
		return "", fmt.Errorf("hash: %w", bcrypt.InvalidCostError(b.rounds))
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), b.rounds)
	if err != nil {
		return "", fmt.Errorf("hash: %w", err)
	}

	// Go's bcrypt writes $2a$. A $2y$ hash is the same, and other
	// bcrypt libraries write and expect $2y$.
	return "$2y$" + strings.TrimPrefix(string(hashed), "$2a$"), nil
}

func (b bcryptDriver) needsRehash(hashed string) bool {
	if !strings.HasPrefix(hashed, "$2y$") {
		return true
	}
	cost, err := bcrypt.Cost([]byte(hashed))

	return err != nil || cost != b.rounds
}

func isBcrypt(hashed string) bool {
	return strings.HasPrefix(hashed, "$2y$") || strings.HasPrefix(hashed, "$2b$") || strings.HasPrefix(hashed, "$2a$")
}

// checkBcrypt reports whether password matches the $2y$, $2a$, or $2b$ hash in
// hashed.
func checkBcrypt(password, hashed string) bool {
	return bcrypt.CompareHashAndPassword([]byte("$2a$"+hashed[4:]), []byte(password)) == nil
}
