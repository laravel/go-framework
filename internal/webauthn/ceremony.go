package webauthn

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
)

// Errors that callers may want to tell apart. Every other failure wraps
// ErrInvalid. All of them are meant for logs, never for the person
// completing the ceremony.
var (
	// ErrInvalid is wrapped by every failed verification.
	ErrInvalid = errors.New("webauthn: verification failed")
	// ErrUnsupportedAttestation is returned for an attestation statement
	// format other than "none". Relying parties using this package request
	// attestation "none" (§5.4.7), and clients honoring that request replace
	// any other statement with "none" (§5.4.7, §8.7).
	ErrUnsupportedAttestation = fmt.Errorf("%w: only the none attestation statement format is supported", ErrInvalid)
	// ErrSignCount is returned when the signature counter of a credential
	// that isn't backup eligible did not increase, which may mean the
	// authenticator was cloned (§6.1.1, step 22 of §7.2).
	ErrSignCount = fmt.Errorf("%w: the signature counter did not increase", ErrInvalid)
)

// Maximum sizes of the decoded fields a client sends. They are far above
// what authenticators produce, and bound the work an attacker can cause.
const (
	MaxClientDataJSON    = 4 << 10
	MaxAttestationObject = 16 << 10
	MaxAuthenticatorData = 4 << 10
	MaxSignature         = 1 << 10
)

// Ceremony holds what the relying party expects of a registration or
// authentication ceremony.
type Ceremony struct {
	// Challenge is the random challenge the relying party sent in the
	// options and kept for this ceremony only.
	Challenge []byte
	// RPID is the relying party ID, a domain such as example.com.
	RPID string
	// Origins lists the exact origins the client may report, such as
	// https://example.com.
	Origins []string
	// RequireUserVerification rejects responses without the UV flag, as the
	// relying party requested with userVerification "required".
	RequireUserVerification bool
	// Algorithms lists the COSE algorithms the relying party requested in
	// pubKeyCredParams. Registrations only. Empty means [Algorithms].
	Algorithms []int64
}

// Credential is a credential that VerifyRegistration accepted, with
// everything the relying party stores for later authentications (§4,
// "credential record").
type Credential struct {
	// ID is the credential ID.
	ID []byte
	// PublicKey is the credential public key in its COSE_Key encoding.
	PublicKey []byte
	// Algorithm is the COSE algorithm of PublicKey.
	Algorithm int64
	// SignCount is the authenticator's initial signature counter.
	SignCount uint32
	// AAGUID identifies the authenticator model, or is all zeros.
	AAGUID [16]byte
	// BackupEligible reports whether the credential may be synced across
	// devices. It never changes for a credential.
	BackupEligible bool
	// BackedUp reports whether the credential is currently backed up.
	BackedUp bool
}

// Stored is the part of a credential record that VerifyAssertion checks an
// assertion against.
type Stored struct {
	// PublicKey is the credential public key in its COSE_Key encoding.
	PublicKey []byte
	// SignCount is the last signature counter the relying party stored.
	SignCount uint32
	// BackupEligible is the backup eligibility the credential registered
	// with.
	BackupEligible bool
}

// Assertion is an authentication that VerifyAssertion accepted.
type Assertion struct {
	// SignCount is the signature counter the authenticator reported.
	SignCount uint32
	// SignCountRegressed reports that SignCount didn't increase on a
	// backup-eligible credential. VerifyAssertion accepts that: the
	// credential is copied between devices by design, and a provider that
	// syncs a counter between them can report an older one. The relying
	// party should keep its stored counter, and may act on the signal.
	SignCountRegressed bool
	// BackedUp is the current backup state to store.
	BackedUp bool
	// UserVerified reports whether the authenticator verified the user.
	UserVerified bool
}

// clientData is the collected client data (§5.8.1). Members this package
// does not read, such as tokenBinding, are ignored as §5.8.1.2 requires.
type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin *bool  `json:"crossOrigin"`
}

// VerifyRegistration verifies a registration ceremony's response
// (§7.1, "Registering a New Credential") and returns the new credential.
// clientDataJSON and attestationObject are the decoded fields of the
// AuthenticatorAttestationResponse.
//
// The caller still has to check that no other user has registered the
// credential ID (step 26) before storing it.
func VerifyRegistration(c Ceremony, clientDataJSON, attestationObject []byte) (*Credential, error) {
	if len(attestationObject) > MaxAttestationObject {
		return nil, fail("the attestation object is %d bytes", len(attestationObject))
	}
	// Steps 5 to 11: verify the client data.
	if err := c.verifyClientData(clientDataJSON, "webauthn.create"); err != nil {
		return nil, err
	}

	// Step 13: decode the attestation object (§6.5.4).
	authData, format, statement, err := decodeAttestationObject(attestationObject)
	if err != nil {
		return nil, err
	}
	parsed, err := ParseAuthenticatorData(authData)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	// Steps 14 to 17: the RP ID hash and the UP, UV, BE, and BS flags.
	// Steps 18 and 19 leave BE and BS to the caller, which stores them.
	if err := c.verifyAuthenticatorData(parsed); err != nil {
		return nil, err
	}

	// Step 20: the attested credential data and its algorithm.
	credential := parsed.Credential
	if credential == nil {
		return nil, fail("the authenticator data has no attested credential data")
	}
	if !slices.Contains(c.algorithms(), credential.PublicKey.Algorithm) {
		return nil, fail("algorithm %d was not requested", credential.PublicKey.Algorithm)
	}

	// Steps 21 to 24: only the none format is supported, whose statement is
	// an empty map (§8.7). It conveys no attestation, so there are no trust
	// anchors to find (step 23) or trust path to assess (step 24).
	if format != "none" {
		return nil, fmt.Errorf("%w (got %q)", ErrUnsupportedAttestation, format)
	}
	if len(statement) != 0 {
		return nil, fail("the none attestation statement is not empty")
	}

	// Step 25: the credential ID length, checked while parsing.
	// Step 28 concerns extensions, which this package does not request.

	return &Credential{
		ID:             credential.ID,
		PublicKey:      credential.PublicKeyCOSE,
		Algorithm:      credential.PublicKey.Algorithm,
		SignCount:      parsed.SignCount,
		AAGUID:         credential.AAGUID,
		BackupEligible: parsed.BackupEligible(),
		BackedUp:       parsed.BackedUp(),
	}, nil
}

// VerifyAssertion verifies an authentication ceremony's response (§7.2,
// "Verifying an Authentication Assertion") against the stored credential.
// clientDataJSON, authenticatorData, and signature are the decoded fields of
// the AuthenticatorAssertionResponse.
//
// The caller must already have found stored by the response's credential ID,
// checked it against allowCredentials if the options listed any (step 5),
// and identified the user (step 6): the response's userHandle, which must be
// present when the user wasn't identified beforehand, belongs to the
// credential's owner.
func VerifyAssertion(c Ceremony, stored Stored, clientDataJSON, authenticatorData, signature []byte) (*Assertion, error) {
	if len(authenticatorData) > MaxAuthenticatorData || len(signature) > MaxSignature {
		return nil, fail("the authenticator data or signature is too long")
	}
	key, err := ParsePublicKey(stored.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("%w: the stored public key: %w", ErrInvalid, err)
	}

	// Steps 8 to 14: verify the client data.
	if err := c.verifyClientData(clientDataJSON, "webauthn.get"); err != nil {
		return nil, err
	}

	parsed, err := ParseAuthenticatorData(authenticatorData)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	// Assertions never include attested credential data (§6.1, AT flag).
	if parsed.Credential != nil {
		return nil, fail("the assertion includes attested credential data")
	}

	// Steps 15 to 18: the RP ID hash and the UP, UV, BE, and BS flags.
	if err := c.verifyAuthenticatorData(parsed); err != nil {
		return nil, err
	}
	// Step 19: backup eligibility is fixed when a credential is created, so
	// a change means this is not the authenticator that registered it.
	if parsed.BackupEligible() != stored.BackupEligible {
		return nil, fail("the backup eligibility flag changed")
	}

	// Steps 20 and 21: the signature over authenticatorData || hash, where
	// hash is the SHA-256 of clientDataJSON.
	hash := sha256.Sum256(clientDataJSON)
	signed := append(append(make([]byte, 0, len(authenticatorData)+len(hash)), authenticatorData...), hash[:]...)
	if !key.Verify(signed, signature) {
		return nil, fail("the signature is invalid")
	}

	// Step 22: the signature counter. Authenticators without a counter,
	// such as most synced passkeys, always report 0, and 0 stays allowed
	// after 0. Otherwise the counter should grow, and §6.1.1 leaves what to
	// do when it doesn't to relying party policy. A credential that isn't
	// backup eligible lives on one authenticator, so a counter that didn't
	// grow suggests a clone, and the ceremony fails. A backup-eligible
	// credential is copied between devices by design, so the ceremony
	// succeeds and reports the regression instead of locking the user out.
	assertion := &Assertion{SignCount: parsed.SignCount, BackedUp: parsed.BackedUp(), UserVerified: parsed.UserVerified()}
	if (parsed.SignCount != 0 || stored.SignCount != 0) && parsed.SignCount <= stored.SignCount {
		if !stored.BackupEligible {
			return nil, fmt.Errorf("%w (stored %d, received %d)", ErrSignCount, stored.SignCount, parsed.SignCount)
		}
		assertion.SignCountRegressed = true
	}

	return assertion, nil
}

// verifyClientData checks the collected client data of either ceremony
// (§7.1 steps 5 to 11, §7.2 steps 8 to 14).
func (c Ceremony) verifyClientData(clientDataJSON []byte, ceremony string) error {
	if len(clientDataJSON) > MaxClientDataJSON {
		return fail("clientDataJSON is %d bytes", len(clientDataJSON))
	}
	// encoding/json/v2 rejects invalid UTF-8 and duplicate member names, so
	// a client cannot send two challenges or origins and have them read
	// differently elsewhere.
	var data clientData
	if err := json.Unmarshal(clientDataJSON, &data); err != nil {
		return fail("clientDataJSON is not valid JSON: %v", err)
	}

	if data.Type != ceremony {
		return fail("the client data type is %q, not %q", data.Type, ceremony)
	}

	challenge, err := base64.RawURLEncoding.Strict().DecodeString(data.Challenge)
	if err != nil || len(c.Challenge) == 0 || subtle.ConstantTimeCompare(challenge, c.Challenge) != 1 {
		return fail("the challenge does not match")
	}

	if !slices.Contains(c.Origins, data.Origin) {
		return fail("the origin %q is not allowed", data.Origin)
	}

	// §5.8.1: crossOrigin is true when the ceremony ran in a cross-origin
	// iframe. This package never allows that, so topOrigin, which the
	// client only sets in that case, is never read.
	if data.CrossOrigin != nil && *data.CrossOrigin {
		return fail("cross-origin ceremonies are not allowed")
	}

	return nil
}

// verifyAuthenticatorData checks what both ceremonies check of the
// authenticator data (§7.1 steps 14 to 17, §7.2 steps 15 to 18).
func (c Ceremony) verifyAuthenticatorData(parsed *AuthenticatorData) error {
	expected := sha256.Sum256([]byte(c.RPID))
	if c.RPID == "" || subtle.ConstantTimeCompare(parsed.RPIDHash[:], expected[:]) != 1 {
		return fail("the RP ID hash does not match %q", c.RPID)
	}
	if !parsed.UserPresent() {
		return fail("the user was not present")
	}
	if c.RequireUserVerification && !parsed.UserVerified() {
		return fail("the user was not verified")
	}
	// BS without BE was rejected by ParseAuthenticatorData.

	return nil
}

func (c Ceremony) algorithms() []int64 {
	if len(c.Algorithms) == 0 {
		return Algorithms
	}

	return c.Algorithms
}

// decodeAttestationObject decodes an attestation object (§6.5.4): a CBOR map
// with the text keys "fmt", "attStmt", and "authData".
func decodeAttestationObject(attestationObject []byte) ([]byte, string, cborMap, error) {
	value, err := decodeCBOR(attestationObject)
	if err != nil {
		return nil, "", nil, fmt.Errorf("%w: the attestation object: %w", ErrInvalid, err)
	}
	object, ok := value.(cborMap)
	if !ok {
		return nil, "", nil, fail("the attestation object is not a map")
	}
	format, formatOK := object["fmt"].(string)
	statement, statementOK := object["attStmt"].(cborMap)
	authData, authDataOK := object["authData"].([]byte)
	if !formatOK || !statementOK || !authDataOK {
		return nil, "", nil, fail("the attestation object needs fmt, attStmt, and authData")
	}

	return authData, format, statement, nil
}

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}
