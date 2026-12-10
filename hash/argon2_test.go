package hash_test

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"go.laravel.com/hash"
	"go.laravel.com/web"
)

// Based on PHP's password_hash with "password" (m=19456, t=2, p=1, OWASP standard baseline)
const (
	argon2idHash = "$argon2id$v=19$m=19456,t=2,p=1$Q1FVL25WenFOZXdWUkdueA$lQ1pQC1Y95+K/TFufRKrJGsNCc+fgLRG42UbV6swZeA"
	argon2iHash  = "$argon2i$v=19$m=19456,t=2,p=1$ZWJ4dng2MHJ2b01hdVp5UQ$Z/HYaIZmxU9ttxIG5cLmwcfdiHME3+xamkYj+b1/auw"
)

// cheap hashes quickly in tests.
var cheap = hash.Hasher{Driver: hash.Argon2id, Memory: 64, Time: 1}

func TestArgon2HashesUseTheEncodedFormatOtherLibrariesRead(t *testing.T) {
	for driver, format := range map[hash.Driver]*regexp.Regexp{
		hash.Argon2id: regexp.MustCompile(`^\$argon2id\$v=19\$m=19456,t=2,p=1\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}$`),
		hash.Argon2i:  regexp.MustCompile(`^\$argon2i\$v=19\$m=19456,t=2,p=1\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}$`),
	} {
		hasher := hash.Hasher{Driver: driver}
		hashed, err := hasher.Make("secret")
		if err != nil {
			t.Fatal(err)
		}

		if !format.MatchString(hashed) {
			t.Errorf("the %s hash %q doesn't have the default parameters, a 16-byte salt, and a 32-byte key", driver, hashed)
		}
		if !hash.Check("secret", hashed) || hash.Check("Secret", hashed) {
			t.Errorf("Check doesn't tell the right password from a wrong one for %s", driver)
		}
		if hasher.NeedsRehash(hashed) {
			t.Errorf("a fresh %s hash needs a rehash", driver)
		}
	}
}

func TestCheckReadsArgon2HashesFromOtherLibraries(t *testing.T) {
	for _, hashed := range []string{argon2idHash, argon2iHash} {
		if !hash.Check("password", hashed) || hash.Check("Password", hashed) {
			t.Errorf("Check doesn't tell the right password from a wrong one for %s", hashed)
		}
	}
	if (hash.Hasher{Driver: hash.Argon2id}).NeedsRehash(argon2idHash) || (hash.Hasher{Driver: hash.Argon2i}).NeedsRehash(argon2iHash) {
		t.Error("a hash with the default parameters needs a rehash")
	}
}

func TestCheckRejectsMalformedArgon2Hashes(t *testing.T) {
	salt, key := "Q1FVL25WenFOZXdWUkdueA", "lQ1pQC1Y95+K/TFufRKrJGsNCc+fgLRG42UbV6swZeA"

	for _, hashed := range []string{
		"$argon2id$",
		"$argon2id$v=16$m=19456,t=2,p=1$" + salt + "$" + key,
		"$argon2id$m=19456,t=2,p=1$" + salt + "$" + key,
		"$argon2id$v=19$t=2,m=19456,p=1$" + salt + "$" + key,
		"$argon2id$v=19$m=19456,t=2$" + salt + "$" + key,
		"$argon2id$v=19$m=19456,t=0,p=1$" + salt + "$" + key,
		"$argon2id$v=19$m=19456,t=2,p=0$" + salt + "$" + key,
		"$argon2id$v=19$m=19456,t=2,p=256$" + salt + "$" + key,
		"$argon2id$v=19$m=7,t=2,p=1$" + salt + "$" + key,
		"$argon2id$v=19$m=19456,t=2,p=1$" + salt + "==$" + key,
		"$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$",
		"$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$" + key + "$",
		"$argon2i$v=19$m=19456,t=2,p=1$" + salt + "$" + key,
	} {
		if hash.Check("password", hashed) {
			t.Errorf("Check accepts the malformed hash %q", hashed)
		}
		if !(hash.Hasher{Driver: hash.Argon2id}).NeedsRehash(hashed) {
			t.Errorf("the malformed hash %q doesn't need a rehash", hashed)
		}
	}
}

func TestArgon2HashesNeedARehashWhenTheParametersChange(t *testing.T) {
	hashed, err := cheap.Make("secret")
	if err != nil {
		t.Fatal(err)
	}

	for _, other := range []hash.Hasher{
		{Driver: hash.Argon2id, Memory: 128, Time: 1},
		{Driver: hash.Argon2id, Memory: 64, Time: 2},
		{Driver: hash.Argon2id, Memory: 64, Time: 1, Threads: 2},
		{Driver: hash.Argon2i, Memory: 64, Time: 1},
	} {
		if !other.NeedsRehash(hashed) {
			t.Errorf("%+v doesn't rehash %q", other, hashed)
		}
	}
	if cheap.NeedsRehash(hashed) {
		t.Errorf("the hasher that made %q wants to rehash it", hashed)
	}
}

func TestMakeRejectsArgon2ParametersOutsideTheirRange(t *testing.T) {
	for _, hasher := range []hash.Hasher{
		{Driver: hash.Argon2id, Time: -1},
		{Driver: hash.Argon2id, Threads: hash.MaxThreads + 1},
		{Driver: hash.Argon2id, Threads: -1},
		{Driver: hash.Argon2i, Memory: 15, Threads: 2},
		{Driver: hash.Argon2i, Memory: 1 << 32},
	} {
		if _, err := hasher.Make("secret"); err == nil {
			t.Errorf("Make accepted %+v", hasher)
		}
	}
}

func TestArgon2HashesPasswordsUpTo4096Bytes(t *testing.T) {
	if _, err := cheap.Make(strings.Repeat("a", hash.ArgonMaxBytes)); err != nil {
		t.Errorf("Make refused a password of exactly %d bytes: %v", hash.ArgonMaxBytes, err)
	}

	_, err := cheap.Make(strings.Repeat("a", hash.ArgonMaxBytes+1))
	if !errors.Is(err, hash.ErrTooLong) || web.StatusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("Make returned %v, want ErrTooLong with a 422", err)
	}
	if err == nil || err.Error() != "The password may not be longer than 4096 bytes." {
		t.Errorf("Make returned %v, want it to name the 4096-byte limit", err)
	}
	if got := cheap.MaxBytes(); got != hash.ArgonMaxBytes {
		t.Errorf("MaxBytes() = %d, want %d", got, hash.ArgonMaxBytes)
	}

	hashed, _ := cheap.Make("secret")
	if hash.Check(strings.Repeat("a", hash.ArgonMaxBytes+1), hashed) {
		t.Error("Check accepts a password longer than the limit")
	}
}
