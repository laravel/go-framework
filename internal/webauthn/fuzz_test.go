package webauthn

import (
	"encoding/hex"
	"errors"
	"testing"
)

// Seeds for the fuzzers: an attestation object with an ES256 credential, and
// its authenticator data, as passkeystest produces them, and pieces of both.
const (
	seedAuthData          = "49960de5880e8c687434170f6476605b8fe4aeb9a28632c7995cf3ba831d97635d00000000000000000000000000000000000000000010000102030405060708090a0b0c0d0e0fa5010203262001215820" + "6b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c296" + "225820" + "4fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5"
	seedAttestationPrefix = "a363666d74646e6f6e656761747453746d74a068617574684461746159"
)

func seeds() [][]byte {
	authData, _ := hex.DecodeString(seedAuthData)
	object, _ := hex.DecodeString(seedAttestationPrefix)
	object = append(object, byte(len(authData)>>8), byte(len(authData)))
	object = append(object, authData...)
	withExtensions := append([]byte(nil), authData...)
	withExtensions[32] |= flagED
	withExtensions = append(withExtensions, 0xa1, 0x63, 'f', 'o', 'o', 0xf5)
	assertion := append([]byte(nil), authData[:37]...)
	assertion[32] = flagUP | flagUV

	return [][]byte{object, authData, assertion, withExtensions, {0xa0}, {0x9f, 0xff}, {0xbf, 0x01, 0x02, 0xff}}
}

// FuzzDecodeCBOR checks that the decoder never panics, never reads past its
// input, and accepts only what it promises to accept.
func FuzzDecodeCBOR(f *testing.F) {
	for _, seed := range seeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		value, rest, err := decodeCBORFirst(data)
		if err != nil {
			if !errors.Is(err, errCBOR) {
				t.Fatalf("the error %v doesn't wrap errCBOR", err)
			}
			if _, err := decodeCBOR(data); err == nil {
				t.Fatal("decodeCBOR accepted what decodeCBORFirst rejected")
			}

			return
		}
		if len(rest) > len(data) || (len(rest) == len(data) && len(data) > 0) {
			t.Fatalf("decoding consumed %d of %d bytes", len(data)-len(rest), len(data))
		}
		whole, err := decodeCBOR(data)
		if (err == nil) != (len(rest) == 0) {
			t.Fatalf("decodeCBOR returned %v with %d bytes left", err, len(rest))
		}
		if err == nil {
			checkValue(t, whole, 0)
		}
		checkValue(t, value, 0)
	})
}

// checkValue fails unless v holds only the types the decoder promises, with
// integer or text map keys, at most maxDepth containers deep.
func checkValue(t *testing.T, v any, depth int) {
	switch v := v.(type) {
	case nil, bool, int64, string, []byte:
	case []any:
		if depth+1 > maxDepth {
			t.Fatalf("nesting of %d", depth+1)
		}
		for _, item := range v {
			checkValue(t, item, depth+1)
		}
	case cborMap:
		if depth+1 > maxDepth {
			t.Fatalf("nesting of %d", depth+1)
		}
		for key, item := range v {
			switch key.(type) {
			case int64, string:
			default:
				t.Fatalf("a %T map key", key)
			}
			checkValue(t, item, depth+1)
		}
	default:
		t.Fatalf("an unexpected %T", v)
	}
}

// FuzzDecodeAuthenticatorData checks that parsing never panics and that what
// it accepts satisfies §6.1's structure.
func FuzzDecodeAuthenticatorData(f *testing.F) {
	for _, seed := range seeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		parsed, err := ParseAuthenticatorData(data)
		if err != nil {
			if parsed != nil {
				t.Fatal("a parse error returned data")
			}

			return
		}
		if len(data) < 37 {
			t.Fatalf("accepted %d bytes", len(data))
		}
		if parsed.BackedUp() && !parsed.BackupEligible() {
			t.Fatal("accepted BS without BE")
		}
		if (parsed.Flags&flagAT != 0) != (parsed.Credential != nil) {
			t.Fatal("the AT flag and the attested credential data disagree")
		}
		if c := parsed.Credential; c != nil {
			if len(c.ID) == 0 || len(c.ID) > MaxCredentialIDLength || c.PublicKey == nil {
				t.Fatalf("accepted the credential %+v", c)
			}
			// The stored encoding parses back to a key of the same algorithm.
			key, err := ParsePublicKey(c.PublicKeyCOSE)
			if err != nil || key.Algorithm != c.PublicKey.Algorithm {
				t.Fatalf("the stored key doesn't parse back: %v", err)
			}
		}
	})
}

// FuzzParsePublicKey checks that COSE key parsing and verification never
// panic on any input.
func FuzzParsePublicKey(f *testing.F) {
	authData, _ := hex.DecodeString(seedAuthData)
	f.Add(authData[55:], []byte("message"), []byte{0x30, 0x06, 0x02, 0x01, 0x01, 0x02, 0x01, 0x01})
	f.Fuzz(func(t *testing.T, cose, message, signature []byte) {
		key, err := ParsePublicKey(cose)
		if err != nil {
			return
		}
		if key.Verify(message, signature) {
			t.Fatal("a fuzzed signature verified")
		}
	})
}

func TestTheFuzzSeedsParse(t *testing.T) {
	all := seeds()
	if _, err := decodeCBOR(all[0]); err != nil {
		t.Fatalf("the attestation object seed: %v", err)
	}
	for _, seed := range all[1:4] {
		if _, err := ParseAuthenticatorData(seed); err != nil {
			t.Fatalf("the authenticator data seed %x: %v", seed, err)
		}
	}
}
