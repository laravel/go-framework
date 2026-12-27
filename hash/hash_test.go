package hash_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"go.laravel.com/hash"
	"go.laravel.com/web"
)

func TestHashesAreBcryptsY(t *testing.T) {
	hasher := hash.Hasher{Rounds: 5}

	hashed, err := hasher.Make("secret")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(hashed, "$2y$05$") {
		t.Errorf("the hash %q isn't a $2y$ hash with 5 rounds", hashed)
	}
	if !hash.Check("secret", hashed) || hash.Check("Secret", hashed) {
		t.Errorf("Check doesn't tell the right password from a wrong one")
	}
	if hasher.NeedsRehash(hashed) || !(hash.Hasher{Rounds: 6}).NeedsRehash(hashed) {
		t.Errorf("NeedsRehash doesn't compare the hash's rounds with the hasher's")
	}
}

func TestMakeRejectsRoundsOutsideTheBcryptRange(t *testing.T) {
	for _, rounds := range []int{hash.MinRounds - 1, hash.MaxRounds + 1} {
		if _, err := (hash.Hasher{Rounds: rounds}).Make("secret"); err == nil {
			t.Errorf("Make accepted %d rounds", rounds)
		}
	}
}

func TestArgonDriversHashVerifyAndDetectRehash(t *testing.T) {
	for _, tc := range []struct {
		driver hash.Driver
		prefix string
	}{
		{driver: hash.Argon, prefix: "$argon2i$v=19$m=1024,t=2,p=2$"},
		{driver: hash.Argon2id, prefix: "$argon2id$v=19$m=1024,t=2,p=2$"},
	} {
		hasher := hash.Hasher{Driver: tc.driver, Memory: 1024, Time: 2, Threads: 2}

		first, err := hasher.Make("secret")
		if err != nil {
			t.Fatalf("%s Make failed: %v", tc.driver, err)
		}
		second, err := hasher.Make("secret")
		if err != nil {
			t.Fatalf("%s second Make failed: %v", tc.driver, err)
		}
		if first == second {
			t.Errorf("%s Make produced identical hashes without distinct salts", tc.driver)
		}
		if !strings.HasPrefix(first, tc.prefix) {
			t.Errorf("%s hash %q does not start with %q", tc.driver, first, tc.prefix)
		}
		if !hash.Check("secret", first) || hash.Check("Secret", first) {
			t.Errorf("%s Check did not distinguish right and wrong passwords", tc.driver)
		}

		if hasher.NeedsRehash(first) {
			t.Errorf("%s NeedsRehash returned true for matching parameters", tc.driver)
		}
		if !(hash.Hasher{Driver: tc.driver, Memory: 2048, Time: 2, Threads: 2}).NeedsRehash(first) {
			t.Errorf("%s NeedsRehash ignored memory change", tc.driver)
		}
		if !(hash.Hasher{Driver: tc.driver, Memory: 1024, Time: 3, Threads: 2}).NeedsRehash(first) {
			t.Errorf("%s NeedsRehash ignored time change", tc.driver)
		}
		if !(hash.Hasher{Driver: tc.driver, Memory: 1024, Time: 2, Threads: 1}).NeedsRehash(first) {
			t.Errorf("%s NeedsRehash ignored threads change", tc.driver)
		}

		otherDriver := hash.Argon2id
		if tc.driver == hash.Argon2id {
			otherDriver = hash.Argon
		}
		if !(hash.Hasher{Driver: otherDriver, Memory: 1024, Time: 2, Threads: 2}).NeedsRehash(first) {
			t.Errorf("NeedsRehash did not flag switching from %s to %s", tc.driver, otherDriver)
		}
		if !(hash.Hasher{Rounds: 4}).NeedsRehash(first) {
			t.Errorf("bcrypt NeedsRehash did not flag an %s hash", tc.driver)
		}
	}
}

func TestMakeRejectsInvalidArgonParametersAndUnknownDrivers(t *testing.T) {
	for _, invalid := range []hash.Hasher{
		{Driver: "md5"},
		{Driver: hash.Argon2id, Memory: hash.MinArgonMemory - 1, Time: 1, Threads: 1},
		{Driver: hash.Argon2id, Memory: hash.MaxArgonMemory + 1, Time: 1, Threads: 1},
		{Driver: hash.Argon2id, Memory: 1024, Time: -1, Threads: 1},
		{Driver: hash.Argon2id, Memory: 1024, Time: hash.MaxArgonTime + 1, Threads: 1},
		{Driver: hash.Argon2id, Memory: 1024, Time: 1, Threads: -1},
		{Driver: hash.Argon2id, Memory: 1024, Time: 1, Threads: hash.MaxArgonThreads + 1},
		{Driver: hash.Argon2id, Memory: 8, Time: 1, Threads: 2},
	} {
		if _, err := invalid.Make("secret"); err == nil {
			t.Errorf("Make accepted invalid hasher %+v", invalid)
		}
		if err := invalid.Validate(); err == nil {
			t.Errorf("Validate accepted invalid hasher %+v", invalid)
		}
	}
}

func TestCheckReadsHashesFromOtherLibraries(t *testing.T) {
	// Bcrypt hash of "password" at cost 10.
	const classicBcrypt = "$2y$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi"

	for _, hashed := range []string{classicBcrypt, "$2a$" + classicBcrypt[4:], "$2b$" + classicBcrypt[4:]} {
		if !hash.Check("password", hashed) {
			t.Errorf("Check rejects the right password for %s", hashed[:4])
		}
	}

	// Reference PHC hashes for "test" and "password".
	for _, tc := range []struct {
		password string
		hashed   string
	}{
		{"test", "$argon2i$v=19$m=65536,t=3,p=1$OEVjWWs2Z3YvWlNZQ0ZmNw$JKin7ahjmh8JYvMyFcXri0Ss/Uvd3uYpD7MG6C/5Cy0"},
		{"test", "$argon2id$v=19$m=1024,t=2,p=2$WS90MHJhd3AwSC5xTDJpZg$8tn2DaIJR2/UX4Cjcy2t3EZaLDL/qh+NbLQAOvTmdAg"},
		{"password", "$argon2id$v=19$m=256,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4"},
	} {
		if !hash.Check(tc.password, tc.hashed) {
			t.Errorf("Check rejected valid hash %q", tc.hashed)
		}
		if hash.Check(tc.password+"x", tc.hashed) {
			t.Errorf("Check accepted wrong password for %q", tc.hashed)
		}
	}

	for _, malformed := range []string{
		"",
		"password",
		"$argon2d$v=19$m=65536,t=2,p=1$YzI5dFpYTmhiSFFBQUFBQUFBQUFBQQ$Jxy74cswY2mq9y+u+iJcJy8EqOp4t/C7DWDzGwGB3IM",
		"$argon2id$v=16$m=1024,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=99999999,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=256,t=999,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=8,t=1,p=2$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=256,t=2,p=1$short$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=256,t=2,p=1$c29tZXNhbHQ$!!!",
	} {
		if hash.Check("password", malformed) {
			t.Errorf("Check accepted malformed or unsupported hash %q", malformed)
		}
	}

	if !(hash.Hasher{Rounds: 10}).NeedsRehash("$2a$" + classicBcrypt[4:]) {
		t.Errorf("a $2a$ hash doesn't need a rehash into $2y$")
	}
	if !(hash.Hasher{Driver: hash.Argon2id, Memory: 1024, Time: 1, Threads: 1}).NeedsRehash(classicBcrypt) {
		t.Errorf("an argon2id hasher did not flag a bcrypt hash for rehashing")
	}
}

func TestPasswordsLongerThanBcryptReadsAreRefusedOnlyForBcrypt(t *testing.T) {
	longPassword := strings.Repeat("a", hash.MaxBytes+1)

	_, err := hash.Hasher{Rounds: 4}.Make(longPassword)
	if !errors.Is(err, hash.ErrTooLong) || web.StatusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("Make returned %v, want ErrTooLong with a 422", err)
	}
	if _, err := (hash.Hasher{Rounds: 4}).Make(strings.Repeat("a", hash.MaxBytes)); err != nil {
		t.Errorf("Make refused a password of exactly %d bytes: %v", hash.MaxBytes, err)
	}

	for _, driver := range []hash.Driver{hash.Argon, hash.Argon2id} {
		hashed, err := (hash.Hasher{Driver: driver, Memory: 1024, Time: 1, Threads: 1}).Make(longPassword)
		if err != nil {
			t.Fatalf("%s Make refused a long password: %v", driver, err)
		}
		if !hash.Check(longPassword, hashed) || hash.Check(longPassword[:hash.MaxBytes], hashed) {
			t.Errorf("%s did not hash bytes past %d", driver, hash.MaxBytes)
		}
	}
}

func TestCheckLoginHandlesMissingAndCrossDriverHashes(t *testing.T) {
	argonHasher := hash.Hasher{Driver: hash.Argon2id, Memory: 1024, Time: 1, Threads: 1}
	bcryptHash, err := (hash.Hasher{Rounds: 4}).Make("secret")
	if err != nil {
		t.Fatal(err)
	}

	if !argonHasher.CheckLogin("secret", bcryptHash) {
		t.Error("CheckLogin rejected a valid bcrypt hash while configured for argon2id")
	}
	if argonHasher.CheckLogin("secret", "") {
		t.Error("CheckLogin accepted an empty hash")
	}
}
