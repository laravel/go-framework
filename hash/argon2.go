package hash

import (
	"cmp"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// ArgonMaxBytes is the maximum length of a password that the Argon2 drivers
// hash, in bytes. Argon2 reads the whole password, so the limit only stops
// arbitrarily long passwords from reaching the hasher. A limit prevents
// DoS-attacks like CVE-2013-5750.
const ArgonMaxBytes = 4096

const (
	// MinTime is the lowest number of Argon2 iterations accepted by [Hasher].
	MinTime = 1
	// MinThreads is the lowest Argon2 parallelism accepted by [Hasher].
	MinThreads = 1
	// MaxThreads is the highest Argon2 parallelism accepted by [Hasher].
	MaxThreads = 255
	// MinMemoryPerThread is the least Argon2 memory, in KiB, that [Hasher]
	// accepts for each thread.
	MinMemoryPerThread = 8
)

// Argon2 hashes use a 16-byte salt and a 32-byte key, as other Argon2
// libraries do by default.
const (
	argon2SaltBytes = 16
	argon2KeyBytes  = 32
)

// argon2Variant is Argon2id or Argon2i: the name in the hash's prefix and the
// function that derives the key.
type argon2Variant struct {
	name string
	key  func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte
}

var (
	argon2id = argon2Variant{name: "argon2id", key: argon2.IDKey}
	argon2i  = argon2Variant{name: "argon2i", key: argon2.Key}
)

// argon2Params are the cost settings stored in an Argon2 hash.
type argon2Params struct {
	memory  int
	time    int
	threads int
}

func (p argon2Params) valid() bool {
	return p.time >= MinTime && p.threads >= MinThreads && p.threads <= MaxThreads &&
		p.memory >= MinMemoryPerThread*p.threads && uint64(p.memory) <= 1<<32-1 && uint64(p.time) <= 1<<32-1
}

// argon2Driver hashes passwords with Argon2id or Argon2i in the encoded
// format $argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>.
type argon2Driver struct {
	variant argon2Variant
	params  argon2Params
}

func newArgon2(variant argon2Variant, h Hasher) argon2Driver {
	return argon2Driver{variant: variant, params: argon2Params{
		memory:  cmp.Or(h.Memory, 19456),
		time:    cmp.Or(h.Time, 2),
		threads: cmp.Or(h.Threads, 1),
	}}
}

func (argon2Driver) maxBytes() int { return ArgonMaxBytes }

func (a argon2Driver) make(password string) (string, error) {
	p := a.params
	if !p.valid() {
		return "", fmt.Errorf("hash: %s needs at least %d iteration, %d to %d threads, and %d KiB of memory per thread, but has %d iterations, %d threads, and %d KiB",
			a.variant.name, MinTime, MinThreads, MaxThreads, MinMemoryPerThread, p.time, p.threads, p.memory)
	}

	salt := make([]byte, argon2SaltBytes)
	_, _ = rand.Read(salt)
	key := a.variant.key([]byte(password), salt, uint32(p.time), uint32(p.memory), uint8(p.threads), argon2KeyBytes)

	return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s", a.variant.name, argon2.Version, p.memory, p.time, p.threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func (a argon2Driver) needsRehash(hashed string) bool {
	hash, ok := parseArgon2(a.variant, hashed)

	return !ok || hash.params != a.params
}

// argon2Hash is a parsed Argon2 hash.
type argon2Hash struct {
	params argon2Params
	salt   []byte
	key    []byte
}

// parseArgon2 parses hashed as a version 19 hash of variant. It reports false
// if hashed is malformed or has parameters that Argon2 doesn't accept.
func parseArgon2(variant argon2Variant, hashed string) (argon2Hash, bool) {
	// "", "argon2id", "v=19", "m=19456,t=2,p=1", salt, key
	parts := strings.Split(hashed, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != variant.name || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return argon2Hash{}, false
	}

	var params argon2Params
	settings := strings.Split(parts[3], ",")
	if len(settings) != 3 {
		return argon2Hash{}, false
	}
	for i, field := range []struct {
		name  string
		value *int
	}{{"m", &params.memory}, {"t", &params.time}, {"p", &params.threads}} {
		raw, ok := strings.CutPrefix(settings[i], field.name+"=")
		if !ok {
			return argon2Hash{}, false
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return argon2Hash{}, false
		}
		*field.value = n
	}
	if !params.valid() {
		return argon2Hash{}, false
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return argon2Hash{}, false
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 {
		return argon2Hash{}, false
	}

	return argon2Hash{params: params, salt: salt, key: key}, true
}

// checkArgon2 reports whether password matches the variant's hash in hashed.
func checkArgon2(variant argon2Variant, password, hashed string) bool {
	if len(password) > ArgonMaxBytes {
		return false
	}
	hash, ok := parseArgon2(variant, hashed)
	if !ok {
		return false
	}
	p := hash.params
	key := variant.key([]byte(password), hash.salt, uint32(p.time), uint32(p.memory), uint8(p.threads), uint32(len(hash.key)))

	return subtle.ConstantTimeCompare(key, hash.key) == 1
}
