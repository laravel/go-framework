package config

import (
	"fmt"
	"strconv"

	"go.laravel.com/hash"
)

// Hashing holds the password hashing configuration.
type Hashing struct {
	// Rounds is the bcrypt cost factor, read from BCRYPT_ROUNDS, between
	// [hash.MinRounds] and [hash.MaxRounds]. Each increment doubles the time
	// required to compute a hash.
	Rounds int
}

func hashingFromEnv(env *Env) Hashing {
	return Hashing{Rounds: Value(env, "BCRYPT_ROUNDS", 12, parseRounds)}
}

func parseRounds(value string) (int, error) {
	rounds, err := strconv.Atoi(value)
	if err != nil || rounds < hash.MinRounds || rounds > hash.MaxRounds {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinRounds, hash.MaxRounds)
	}

	return rounds, nil
}
