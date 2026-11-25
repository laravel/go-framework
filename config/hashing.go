package config

import (
	"fmt"
	"strconv"

	"go.laravel.com/hash"
)

// Hashing holds the password hasher's settings.
type Hashing struct {
	// Rounds is bcrypt's work factor, from BCRYPT_ROUNDS, between 4 and 31.
	// Each extra round doubles the time a hash takes.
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
