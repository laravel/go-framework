package config

import (
	"fmt"
	"strconv"

	"go.laravel.com/hash"
)

// Hashing holds the password hashing configuration.
type Hashing struct {
	// Driver selects the hashing algorithm, read from HASH_DRIVER:
	// [hash.Bcrypt], [hash.Argon], or [hash.Argon2id].
	Driver hash.Driver
	// Bcrypt holds the bcrypt cost settings.
	Bcrypt Bcrypt
	// Argon holds the Argon2i and Argon2id cost settings.
	Argon Argon
}

// Bcrypt holds the bcrypt password hashing settings.
type Bcrypt struct {
	// Rounds is the bcrypt cost factor, read from BCRYPT_ROUNDS, between
	// [hash.MinRounds] and [hash.MaxRounds]. Each increment doubles the time
	// required to compute a hash.
	Rounds int
}

// Argon holds the Argon2 password hashing settings shared by the argon and
// argon2id drivers.
type Argon struct {
	// Memory is the memory cost in kibibytes, read from ARGON_MEMORY. It must
	// be between [hash.MinArgonMemory] and [hash.MaxArgonMemory], and at least
	// 8 times [Argon.Threads].
	Memory int
	// Threads is the parallelism factor, read from ARGON_THREADS, between
	// [hash.MinArgonThreads] and [hash.MaxArgonThreads].
	Threads int
	// Time is the iteration count, read from ARGON_TIME, between
	// [hash.MinArgonTime] and [hash.MaxArgonTime].
	Time int
}

func hashingFromEnv(env *Env) Hashing {
	driver := env.Value("HASH_DRIVER", hash.Bcrypt, parseHashDriver)
	rounds := env.Value("BCRYPT_ROUNDS", 12, parseRounds)
	memory := env.Value("ARGON_MEMORY", 65536, parseArgonMemory)
	threads := env.Value("ARGON_THREADS", 1, parseArgonThreads)
	timeCost := env.Value("ARGON_TIME", 4, parseArgonTime)

	if memory < 8*threads {
		env.record("ARGON_MEMORY", fmt.Errorf(
			"config: ARGON_MEMORY is set to %q, which must be at least 8 times ARGON_THREADS (%d)",
			strconv.Itoa(memory),
			threads,
		))
		memory = 65536
		threads = 1
	}

	return Hashing{
		Driver: driver,
		Bcrypt: Bcrypt{Rounds: rounds},
		Argon: Argon{
			Memory:  memory,
			Threads: threads,
			Time:    timeCost,
		},
	}
}

func parseHashDriver(value string) (hash.Driver, error) {
	driver, err := hash.ParseDriver(value)
	if err != nil {
		return "", fmt.Errorf("isn't bcrypt, argon, or argon2id")
	}

	return driver, nil
}

func parseRounds(value string) (int, error) {
	rounds, err := strconv.Atoi(value)
	if err != nil || rounds < hash.MinRounds || rounds > hash.MaxRounds {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinRounds, hash.MaxRounds)
	}

	return rounds, nil
}

func parseArgonMemory(value string) (int, error) {
	memory, err := strconv.Atoi(value)
	if err != nil || memory < hash.MinArgonMemory || memory > hash.MaxArgonMemory {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinArgonMemory, hash.MaxArgonMemory)
	}

	return memory, nil
}

func parseArgonThreads(value string) (int, error) {
	threads, err := strconv.Atoi(value)
	if err != nil || threads < hash.MinArgonThreads || threads > hash.MaxArgonThreads {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinArgonThreads, hash.MaxArgonThreads)
	}

	return threads, nil
}

func parseArgonTime(value string) (int, error) {
	timeCost, err := strconv.Atoi(value)
	if err != nil || timeCost < hash.MinArgonTime || timeCost > hash.MaxArgonTime {
		return 0, fmt.Errorf("isn't a whole number from %d to %d", hash.MinArgonTime, hash.MaxArgonTime)
	}

	return timeCost, nil
}
