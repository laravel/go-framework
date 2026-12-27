package hash

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	defaultArgonMemory  = 65536
	defaultArgonTime    = 4
	defaultArgonThreads = 1

	argonSaltLen = 16
	argonKeyLen  = 32

	minArgonSaltLen = 8
	maxArgonSaltLen = 64
	minArgonKeyLen  = 4
	maxArgonKeyLen  = 128
)

const (
	// MinArgonMemory is the lowest Argon2 memory cost in kibibytes accepted by
	// [Hasher]. Memory must also be at least 8 times the thread count.
	MinArgonMemory = 8
	// MaxArgonMemory is the highest Argon2 memory cost in kibibytes accepted by
	// [Hasher] and verified by [Check] (512 MiB).
	MaxArgonMemory = 524288
	// MinArgonTime is the lowest Argon2 iteration count accepted by [Hasher].
	MinArgonTime = 1
	// MaxArgonTime is the highest Argon2 iteration count accepted by [Hasher]
	// and verified by [Check].
	MaxArgonTime = 100
	// MinArgonThreads is the lowest Argon2 parallelism factor accepted by
	// [Hasher].
	MinArgonThreads = 1
	// MaxArgonThreads is the highest Argon2 parallelism factor accepted by
	// [Hasher] and verified by [Check].
	MaxArgonThreads = 255
)

type parsedArgon struct {
	driver  Driver
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	hash    []byte
}

func makeArgon(driver Driver, password string, memory, timeCost, threads int) (string, error) {
	if err := validateArgon(memory, timeCost, threads); err != nil {
		return "", err
	}

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("hash: generate salt: %w", err)
	}

	m := uint32(memory)
	t := uint32(timeCost)
	p := uint8(threads)
	derived := deriveArgon(driver, []byte(password), salt, t, m, p, argonKeyLen)

	id := "argon2i"
	if driver == Argon2id {
		id = "argon2id"
	}

	return fmt.Sprintf(
		"$%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		id,
		argon2.Version,
		m,
		t,
		p,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(derived),
	), nil
}

func checkArgon(password, hashed string) bool {
	parsed, ok := parseArgon(hashed)
	if !ok {
		return false
	}

	derived := deriveArgon(parsed.driver, []byte(password), parsed.salt, parsed.time, parsed.memory, parsed.threads, uint32(len(parsed.hash)))

	return subtle.ConstantTimeCompare(derived, parsed.hash) == 1
}

func deriveArgon(driver Driver, password, salt []byte, timeCost, memory uint32, threads uint8, keyLen uint32) []byte {
	if driver == Argon2id {
		return argon2.IDKey(password, salt, timeCost, memory, threads, keyLen)
	}

	return argon2.Key(password, salt, timeCost, memory, threads, keyLen)
}

func parseArgon(hashed string) (parsedArgon, bool) {
	var driver Driver
	var rest string
	switch {
	case strings.HasPrefix(hashed, "$argon2id$"):
		driver = Argon2id
		rest = hashed[len("$argon2id$"):]
	case strings.HasPrefix(hashed, "$argon2i$"):
		driver = Argon
		rest = hashed[len("$argon2i$"):]
	default:
		return parsedArgon{}, false
	}

	parts := strings.Split(rest, "$")
	if len(parts) != 4 {
		return parsedArgon{}, false
	}
	if parts[0] != "v=19" {
		return parsedArgon{}, false
	}

	memory, timeCost, threads, ok := parseArgonParams(parts[1])
	if !ok || validateArgon(memory, timeCost, threads) != nil {
		return parsedArgon{}, false
	}

	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[2])
	if err != nil || len(salt) < minArgonSaltLen || len(salt) > maxArgonSaltLen {
		return parsedArgon{}, false
	}

	sum, err := base64.RawStdEncoding.Strict().DecodeString(parts[3])
	if err != nil || len(sum) < minArgonKeyLen || len(sum) > maxArgonKeyLen {
		return parsedArgon{}, false
	}

	return parsedArgon{
		driver:  driver,
		memory:  uint32(memory),
		time:    uint32(timeCost),
		threads: uint8(threads),
		salt:    salt,
		hash:    sum,
	}, true
}

func parseArgonParams(raw string) (memory, timeCost, threads int, ok bool) {
	fields := strings.Split(raw, ",")
	if len(fields) != 3 {
		return 0, 0, 0, false
	}

	mStr, hasM := strings.CutPrefix(fields[0], "m=")
	tStr, hasT := strings.CutPrefix(fields[1], "t=")
	pStr, hasP := strings.CutPrefix(fields[2], "p=")
	if !hasM || !hasT || !hasP {
		return 0, 0, 0, false
	}

	m, errM := parseUintField(mStr)
	t, errT := parseUintField(tStr)
	p, errP := parseUintField(pStr)
	if errM != nil || errT != nil || errP != nil {
		return 0, 0, 0, false
	}

	return m, t, p, true
}

func parseUintField(raw string) (int, error) {
	if raw == "" || raw[0] < '0' || raw[0] > '9' {
		return 0, strconv.ErrSyntax
	}

	return strconv.Atoi(raw)
}

func validateArgon(memory, timeCost, threads int) error {
	if threads < MinArgonThreads || threads > MaxArgonThreads {
		return fmt.Errorf("hash: argon threads must be between %d and %d, not %d", MinArgonThreads, MaxArgonThreads, threads)
	}
	if timeCost < MinArgonTime || timeCost > MaxArgonTime {
		return fmt.Errorf("hash: argon time must be between %d and %d, not %d", MinArgonTime, MaxArgonTime, timeCost)
	}
	if memory < MinArgonMemory || memory > MaxArgonMemory {
		return fmt.Errorf("hash: argon memory must be between %d and %d KiB, not %d", MinArgonMemory, MaxArgonMemory, memory)
	}
	if memory < 8*threads {
		return fmt.Errorf("hash: argon memory (%d KiB) must be at least 8 times threads (%d)", memory, threads)
	}

	return nil
}
