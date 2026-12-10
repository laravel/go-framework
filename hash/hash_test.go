package hash_test

import (
	"testing"

	"go.laravel.com/hash"
)

func TestDriversPrintTheirNames(t *testing.T) {
	for driver, want := range map[hash.Driver]string{
		hash.Bcrypt:    "bcrypt",
		hash.Argon2id:  "argon2id",
		hash.Argon2i:   "argon2i",
		hash.Driver(9): "Driver(9)",
	} {
		if got := driver.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

func TestCheckVerifiesEveryDriversHashes(t *testing.T) {
	for _, hasher := range []hash.Hasher{{Rounds: 4}, cheap, {Driver: hash.Argon2i, Memory: 64, Time: 1}} {
		hashed, err := hasher.Make("secret")
		if err != nil {
			t.Fatal(err)
		}

		if !hash.Check("secret", hashed) || hash.Check("Secret", hashed) {
			t.Errorf("Check doesn't tell the right password from a wrong one for %s", hasher.Driver)
		}
	}
}

func TestHashesOfAnotherDriverNeedARehash(t *testing.T) {
	bcrypt, _ := hash.Hasher{Rounds: 4}.Make("secret")
	argon2id, _ := cheap.Make("secret")
	argon2i, _ := hash.Hasher{Driver: hash.Argon2i, Memory: 64, Time: 1}.Make("secret")

	for driver, others := range map[hash.Driver][]string{
		hash.Bcrypt:   {argon2id, argon2i},
		hash.Argon2id: {bcrypt, argon2i},
		hash.Argon2i:  {bcrypt, argon2id},
	} {
		for _, hashed := range others {
			if !(hash.Hasher{Driver: driver, Rounds: 4, Memory: 64, Time: 1}).NeedsRehash(hashed) {
				t.Errorf("the %s hasher doesn't rehash %q", driver, hashed)
			}
		}
	}
}

func TestCheckLoginRejectsMissingAccountsForEveryDriver(t *testing.T) {
	for _, hasher := range []hash.Hasher{{Rounds: 4}, cheap, {Driver: hash.Argon2i, Memory: 64, Time: 1}} {
		hashed, err := hasher.Make("secret")
		if err != nil {
			t.Fatal(err)
		}

		if hasher.CheckLogin("secret", "") || hasher.CheckLogin("secret", "secret") {
			t.Errorf("the %s hasher logs in without a hash", hasher.Driver)
		}
		if !hasher.CheckLogin("secret", hashed) || hasher.CheckLogin("Secret", hashed) {
			t.Errorf("the %s hasher doesn't tell the right password from a wrong one", hasher.Driver)
		}
	}
}

func TestAnUnknownDriverDoesntHash(t *testing.T) {
	if _, err := (hash.Hasher{Driver: hash.Driver(9)}).Make("secret"); err == nil {
		t.Error("Make hashed with an unknown driver")
	}
}
