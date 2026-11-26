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

func TestCheckReadsHashesFromOtherBcryptLibraries(t *testing.T) {
	// Another bcrypt library hashed "password" as this.
	const classic = "$2y$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi"

	for _, hashed := range []string{classic, "$2a$" + classic[4:], "$2b$" + classic[4:]} {
		if !hash.Check("password", hashed) {
			t.Errorf("Check rejects the right password for %s", hashed[:4])
		}
	}
	for _, hashed := range []string{"", "password", "$argon2id$v=19$m=65536,t=4,p=1$c29tZXNhbHQ$RdescudvJCsgt3ub+b+dWRWJTmaaJObG"} {
		if hash.Check("password", hashed) {
			t.Errorf("Check accepts %q, which isn't a bcrypt hash", hashed)
		}
	}
	if !(hash.Hasher{Rounds: 10}).NeedsRehash("$2a$" + classic[4:]) {
		t.Errorf("a $2a$ hash doesn't need a rehash into $2y$")
	}
}

func TestPasswordsLongerThanBcryptReadsAreRefused(t *testing.T) {
	_, err := hash.Hasher{Rounds: 4}.Make(strings.Repeat("a", hash.MaxBytes+1))

	if !errors.Is(err, hash.ErrTooLong) || web.StatusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("Make returned %v, want ErrTooLong with a 422", err)
	}
	if _, err := (hash.Hasher{Rounds: 4}).Make(strings.Repeat("a", hash.MaxBytes)); err != nil {
		t.Errorf("Make refused a password of exactly %d bytes: %v", hash.MaxBytes, err)
	}
}
