package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.laravel.com/hash"
)

// Hashing holds the password hashing configuration.
type Hashing struct {
	// Driver selects the password hashing algorithm, read from HASH_DRIVER:
	// bcrypt, argon2id, or argon2i (also "argon").
	Driver hash.Driver
	// Rounds is the bcrypt cost factor, read from BCRYPT_ROUNDS, between
	// [hash.MinRounds] and [hash.MaxRounds]. Each increment doubles the time
	// required to compute a hash.
	Rounds int
	// Memory is the memory Argon2 uses, in KiB, read from ARGON_MEMORY. It
	// must be at least [hash.MinMemoryPerThread] KiB for each thread.
	Memory int
	// Time is the number of Argon2 iterations, read from ARGON_TIME.
	Time int
	// Threads is the Argon2 parallelism, read from ARGON_THREADS, between
	// [hash.MinThreads] and [hash.MaxThreads].
	Threads int
}

// Hasher returns the [hash.Hasher] that h configures.
func (h Hashing) Hasher() hash.Hasher {
	return hash.Hasher{Driver: h.Driver, Rounds: h.Rounds, Memory: h.Memory, Time: h.Time, Threads: h.Threads}
}

func hashingFromEnv(env *Env) Hashing {
	hashing := Hashing{
		Driver:  env.Value("HASH_DRIVER", hash.Bcrypt, parseHashDriver),
		Rounds:  env.Value("BCRYPT_ROUNDS", 12, parseRounds),
		Memory:  env.Value("ARGON_MEMORY", 19456, parseArgonMemory),
		Time:    env.Value("ARGON_TIME", 2, parseArgonTime),
		Threads: env.Value("ARGON_THREADS", 1, parseArgonThreads),
	}
	if hashing.Memory < hash.MinMemoryPerThread*hashing.Threads {
		env.record("ARGON_MEMORY", fmt.Errorf("config: ARGON_MEMORY is set to \"%d\", which is less than %d KiB for each of the %d ARGON_THREADS",
			hashing.Memory, hash.MinMemoryPerThread, hashing.Threads))
		hashing.Memory, hashing.Threads = 19456, 1
	}

	return hashing
}

// parseHashDriver parses a driver name, ignoring case. It also accepts "argon"
// for [hash.Argon2i], the name other Laravel applications use.
func parseHashDriver(value string) (hash.Driver, error) {
	switch strings.ToLower(value) {
	case "bcrypt":
		return hash.Bcrypt, nil
	case "argon2id":
		return hash.Argon2id, nil
	case "argon2i", "argon":
		return hash.Argon2i, nil
	}

	return 0, errors.New("isn't a supported hash driver: bcrypt, argon2id, or argon2i")
}

func parseRounds(value string) (int, error) {
	rounds, err := strconv.Atoi(value)
	if err != nil || rounds < hash.MinRounds || rounds > hash.MaxRounds {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinRounds, hash.MaxRounds)
	}

	return rounds, nil
}

func parseArgonMemory(value string) (int, error) {
	memory, err := strconv.ParseUint(value, 10, 32)
	if err != nil || memory < hash.MinMemoryPerThread {
		return 0, fmt.Errorf("isn't a whole number of KiB from %d to %d", hash.MinMemoryPerThread, uint32(1<<32-1))
	}

	return int(memory), nil
}

func parseArgonTime(value string) (int, error) {
	time, err := strconv.ParseUint(value, 10, 32)
	if err != nil || time < hash.MinTime {
		return 0, fmt.Errorf("isn't a whole number of iterations from %d up", hash.MinTime)
	}

	return int(time), nil
}

func parseArgonThreads(value string) (int, error) {
	threads, err := strconv.Atoi(value)
	if err != nil || threads < hash.MinThreads || threads > hash.MaxThreads {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinThreads, hash.MaxThreads)
	}

	return threads, nil
}
