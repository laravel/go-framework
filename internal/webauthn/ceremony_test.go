package webauthn_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.laravel.com/auth/passkeys/passkeystest"
	"go.laravel.com/internal/webauthn"
)

const (
	origin = "https://example.com"
	rpID   = "example.com"
)

var challenge = []byte("0123456789abcdef0123456789abcdef")

func ceremony() webauthn.Ceremony {
	return webauthn.Ceremony{Challenge: challenge, RPID: rpID, Origins: []string{origin}, RequireUserVerification: true}
}

func creationOptions() string {
	return fmt.Sprintf(`{"rp":{"id":%q},"user":{"id":"dXNlci0x"},"challenge":%q,"pubKeyCredParams":[{"alg":-7},{"alg":-8},{"alg":-257}]}`,
		rpID, base64.RawURLEncoding.EncodeToString(challenge))
}

func requestOptions() string {
	return fmt.Sprintf(`{"rpId":%q,"challenge":%q}`, rpID, base64.RawURLEncoding.EncodeToString(challenge))
}

// register runs a registration with a and returns the verified credential.
func register(t *testing.T, a *passkeystest.Authenticator) *webauthn.Credential {
	t.Helper()
	res, err := a.Register(creationOptions())
	if err != nil {
		t.Fatal(err)
	}
	credential, err := webauthn.VerifyRegistration(ceremony(), res.ClientDataJSON, res.AttestationObject)
	if err != nil {
		t.Fatalf("registration failed: %v", err)
	}

	return credential
}

func stored(c *webauthn.Credential) webauthn.Stored {
	return webauthn.Stored{PublicKey: c.PublicKey, SignCount: c.SignCount, BackupEligible: c.BackupEligible}
}

func TestRealCeremoniesForEachAlgorithm(t *testing.T) {
	for _, alg := range []int64{passkeystest.ES256, passkeystest.EdDSA, passkeystest.RS256} {
		t.Run(fmt.Sprint(alg), func(t *testing.T) {
			a := passkeystest.New(origin)
			a.Algorithm, a.Counter, a.AAGUID = alg, true, [16]byte{1, 2, 3}
			credential := register(t, a)
			if credential.Algorithm != alg || len(credential.ID) != 16 || credential.AAGUID != a.AAGUID || !credential.BackupEligible || !credential.BackedUp {
				t.Fatalf("the credential is %+v", credential)
			}

			for want := uint32(1); want <= 3; want++ {
				res, err := a.Login(requestOptions())
				if err != nil {
					t.Fatal(err)
				}
				assertion, err := webauthn.VerifyAssertion(ceremony(), stored(credential), res.ClientDataJSON, res.AuthenticatorData, res.Signature)
				if err != nil {
					t.Fatalf("login %d failed: %v", want, err)
				}
				if assertion.SignCount != want || !assertion.UserVerified {
					t.Fatalf("the assertion is %+v", assertion)
				}
				credential.SignCount = assertion.SignCount
			}
		})
	}
}

func TestRegistrationRejections(t *testing.T) {
	tests := map[string]struct {
		change  func(a *passkeystest.Authenticator, c *webauthn.Ceremony)
		corrupt func(res *passkeystest.Response)
		want    error
	}{
		"wrong origin":                    {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.Origin = "https://evil.example" }},
		"origin differing only in scheme": {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.Origin = "http://example.com" }},
		"wrong RP ID hash":                {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.RPID = "evil.example" }},
		"wrong challenge": {change: func(_ *passkeystest.Authenticator, c *webauthn.Ceremony) {
			c.Challenge = []byte("another challenge of 32 bytes!!!")
		}},
		"no challenge expected": {change: func(_ *passkeystest.Authenticator, c *webauthn.Ceremony) { c.Challenge = nil }},
		"user not present":      {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.UserPresent = false }},
		"user not verified":     {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.UserVerified = false }},
		"cross origin":          {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.CrossOrigin = true }},
		"packed attestation": {
			change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.Format = "packed" },
			want:   webauthn.ErrUnsupportedAttestation,
		},
		"algorithm not requested": {change: func(a *passkeystest.Authenticator, c *webauthn.Ceremony) {
			a.Algorithm, c.Algorithms = passkeystest.EdDSA, []int64{webauthn.ES256}
		}},
		"backup state without eligibility": {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony) { a.BackupEligible = false }},
		"assertion type": {corrupt: func(res *passkeystest.Response) {
			res.ClientDataJSON = []byte(strings.Replace(string(res.ClientDataJSON), "webauthn.create", "webauthn.get", 1))
		}},
		"duplicate challenge member": {corrupt: func(res *passkeystest.Response) {
			res.ClientDataJSON = []byte(strings.Replace(string(res.ClientDataJSON), `{`, `{"challenge":"AAAA",`, 1))
		}},
		"malformed CBOR":      {corrupt: func(res *passkeystest.Response) { res.AttestationObject = []byte{0xa3, 0x63, 0x66} }},
		"trailing CBOR bytes": {corrupt: func(res *passkeystest.Response) { res.AttestationObject = append(res.AttestationObject, 0) }},
		"indefinite map": {corrupt: func(res *passkeystest.Response) {
			res.AttestationObject = append(append([]byte{0xbf}, res.AttestationObject[1:]...), 0xff)
		}},
		"not JSON": {corrupt: func(res *passkeystest.Response) { res.ClientDataJSON = []byte("{") }},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, c := passkeystest.New(origin), ceremony()
			if test.change != nil {
				test.change(a, &c)
			}
			res, err := a.Register(creationOptions())
			if err != nil {
				t.Fatal(err)
			}
			if test.corrupt != nil {
				test.corrupt(res)
			}
			credential, err := webauthn.VerifyRegistration(c, res.ClientDataJSON, res.AttestationObject)
			if !errors.Is(err, webauthn.ErrInvalid) || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("got %+v, %v", credential, err)
			}
		})
	}
}

func TestUserVerificationIsOnlyCheckedWhenRequired(t *testing.T) {
	a := passkeystest.New(origin)
	a.UserVerified = false
	res, _ := a.Register(creationOptions())
	c := ceremony()
	c.RequireUserVerification = false
	if _, err := webauthn.VerifyRegistration(c, res.ClientDataJSON, res.AttestationObject); err != nil {
		t.Fatal(err)
	}
}

func TestAssertionRejections(t *testing.T) {
	tests := map[string]struct {
		change  func(a *passkeystest.Authenticator, c *webauthn.Ceremony, s *webauthn.Stored)
		corrupt func(res *passkeystest.Response)
		want    error
	}{
		"wrong origin": {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony, _ *webauthn.Stored) {
			a.Origin = "https://evil.example"
		}},
		"wrong RP ID hash":  {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony, _ *webauthn.Stored) { a.RPID = "evil.example" }},
		"user not present":  {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony, _ *webauthn.Stored) { a.UserPresent = false }},
		"user not verified": {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony, _ *webauthn.Stored) { a.UserVerified = false }},
		"cross origin":      {change: func(a *passkeystest.Authenticator, _ *webauthn.Ceremony, _ *webauthn.Stored) { a.CrossOrigin = true }},
		"wrong challenge": {change: func(_ *passkeystest.Authenticator, c *webauthn.Ceremony, _ *webauthn.Stored) {
			c.Challenge = []byte("another challenge of 32 bytes!!!")
		}},
		"backup eligibility changed": {change: func(_ *passkeystest.Authenticator, _ *webauthn.Ceremony, s *webauthn.Stored) {
			s.BackupEligible = false
		}},
		"another credential's key": {change: func(_ *passkeystest.Authenticator, _ *webauthn.Ceremony, s *webauthn.Stored) {
			other := passkeystest.New(origin)
			res, _ := other.Register(creationOptions())
			credential, _ := webauthn.VerifyRegistration(ceremony(), res.ClientDataJSON, res.AttestationObject)
			s.PublicKey = credential.PublicKey
		}},
		"corrupt stored key": {change: func(_ *passkeystest.Authenticator, _ *webauthn.Ceremony, s *webauthn.Stored) {
			s.PublicKey = []byte{0xa0}
		}},
		"bad signature":   {corrupt: func(res *passkeystest.Response) { res.Signature[len(res.Signature)-1] ^= 1 }},
		"empty signature": {corrupt: func(res *passkeystest.Response) { res.Signature = nil }},
		"tampered authenticator data": {corrupt: func(res *passkeystest.Response) {
			// Raising the counter changes the signed bytes.
			binary.BigEndian.PutUint32(res.AuthenticatorData[33:], 1000)
		}},
		"tampered flags": {corrupt: func(res *passkeystest.Response) { res.AuthenticatorData[32] |= 0x40 }},
		"tampered client data": {corrupt: func(res *passkeystest.Response) {
			res.ClientDataJSON = []byte(strings.Replace(string(res.ClientDataJSON), `"crossOrigin":false`, `"crossOrigin":false,"x":1`, 1))
		}},
		"registration type": {corrupt: func(res *passkeystest.Response) {
			res.ClientDataJSON = []byte(strings.Replace(string(res.ClientDataJSON), "webauthn.get", "webauthn.create", 1))
		}},
		"truncated authenticator data": {corrupt: func(res *passkeystest.Response) { res.AuthenticatorData = res.AuthenticatorData[:36] }},
		"trailing authenticator data":  {corrupt: func(res *passkeystest.Response) { res.AuthenticatorData = append(res.AuthenticatorData, 0) }},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, c := passkeystest.New(origin), ceremony()
			s := stored(register(t, a))
			if test.change != nil {
				test.change(a, &c, &s)
			}
			res, err := a.Login(requestOptions())
			if err != nil {
				t.Fatal(err)
			}
			if test.corrupt != nil {
				test.corrupt(res)
			}
			assertion, err := webauthn.VerifyAssertion(c, s, res.ClientDataJSON, res.AuthenticatorData, res.Signature)
			if !errors.Is(err, webauthn.ErrInvalid) || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("got %+v, %v", assertion, err)
			}
		})
	}
}

func TestSignCountZeroStaysAllowed(t *testing.T) {
	a := passkeystest.New(origin)
	credential := register(t, a)
	for range 2 {
		res, _ := a.Login(requestOptions())
		if _, err := webauthn.VerifyAssertion(ceremony(), stored(credential), res.ClientDataJSON, res.AuthenticatorData, res.Signature); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSignCountMustGrowOnceStarted(t *testing.T) {
	for name, count := range map[string]uint32{"equal": 1, "lower": 5} {
		t.Run(name, func(t *testing.T) {
			a := passkeystest.New(origin)
			a.Counter, a.BackupEligible, a.BackedUp = true, false, false
			credential := register(t, a)
			res, _ := a.Login(requestOptions())
			s := stored(credential)
			s.SignCount = count // The authenticator's next counter is 1.
			if assertion, err := webauthn.VerifyAssertion(ceremony(), s, res.ClientDataJSON, res.AuthenticatorData, res.Signature); !errors.Is(err, webauthn.ErrSignCount) {
				t.Fatalf("got %+v, %v", assertion, err)
			}
		})
	}
}

func TestABackupEligibleCredentialsCounterMayGoBackward(t *testing.T) {
	a := passkeystest.New(origin)
	a.Counter = true
	credential := register(t, a)
	res, _ := a.Login(requestOptions())
	s := stored(credential)
	s.SignCount = 5
	assertion, err := webauthn.VerifyAssertion(ceremony(), s, res.ClientDataJSON, res.AuthenticatorData, res.Signature)
	if err != nil || !assertion.SignCountRegressed || assertion.SignCount != 1 {
		t.Fatalf("got %+v, %v", assertion, err)
	}

	res, _ = a.Login(requestOptions())
	s.SignCount = 1
	assertion, err = webauthn.VerifyAssertion(ceremony(), s, res.ClientDataJSON, res.AuthenticatorData, res.Signature)
	if err != nil || assertion.SignCountRegressed || assertion.SignCount != 2 {
		t.Fatalf("a growing counter returned %+v, %v", assertion, err)
	}
}

func TestEmptyNoneStatementIsRequired(t *testing.T) {
	a := passkeystest.New(origin)
	res, _ := a.Register(creationOptions())
	authData := res.AuthenticatorData
	// {"fmt": "none", "attStmt": {"x": 1}, "authData": ...}
	object := append([]byte{0xa3, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa1, 0x61, 'x', 0x01, 0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x59}, byte(len(authData)>>8), byte(len(authData)))
	object = append(object, authData...)
	if _, err := webauthn.VerifyRegistration(ceremony(), res.ClientDataJSON, object); !errors.Is(err, webauthn.ErrInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestClientDataWithoutCrossOriginIsAccepted(t *testing.T) {
	a := passkeystest.New(origin)
	res, _ := a.Register(creationOptions())
	var data map[string]any
	_ = json.Unmarshal(res.ClientDataJSON, &data)
	delete(data, "crossOrigin")
	res.ClientDataJSON, _ = json.Marshal(data)
	if _, err := webauthn.VerifyRegistration(ceremony(), res.ClientDataJSON, res.AttestationObject); err != nil {
		t.Fatal(err)
	}
}

func TestRPIDHashIsSHA256OfTheRPID(t *testing.T) {
	a := passkeystest.New(origin)
	res, _ := a.Register(creationOptions())
	parsed, err := webauthn.ParseAuthenticatorData(res.AuthenticatorData)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.RPIDHash != sha256.Sum256([]byte(rpID)) || parsed.Credential == nil {
		t.Fatalf("parsed %+v", parsed)
	}
}
