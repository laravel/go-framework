package webauthn

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Authenticator data flags (§6.1, Table 1).
const (
	flagUP = 1 << 0 // User Present
	flagUV = 1 << 2 // User Verified
	flagBE = 1 << 3 // Backup Eligibility
	flagBS = 1 << 4 // Backup State
	flagAT = 1 << 6 // Attested credential data included
	flagED = 1 << 7 // Extension data included
)

// MaxCredentialIDLength is the longest credential ID a relying party must
// accept (§5.8.3, and step 25 of §7.1).
const MaxCredentialIDLength = 1023

var errAuthData = errors.New("malformed authenticator data")

// AuthenticatorData is parsed authenticator data (§6.1).
type AuthenticatorData struct {
	// RPIDHash is the SHA-256 hash of the RP ID the credential is scoped to.
	RPIDHash [32]byte
	// Flags holds the flag bits.
	Flags byte
	// SignCount is the authenticator's signature counter, or 0 if it has
	// none.
	SignCount uint32
	// Credential holds the attested credential data, present when the AT
	// flag is set, which it is for registrations.
	Credential *AttestedCredential
}

// AttestedCredential is the attested credential data (§6.5.1) that
// authenticator data includes when a credential is created.
type AttestedCredential struct {
	// AAGUID identifies the authenticator's model, or is all zeros when the
	// client or authenticator chose not to reveal it.
	AAGUID [16]byte
	// ID is the credential ID.
	ID []byte
	// PublicKey is the parsed credential public key.
	PublicKey *PublicKey
	// PublicKeyCOSE is the credential public key exactly as the authenticator
	// encoded it, for storage.
	PublicKeyCOSE []byte
}

// UserPresent reports whether the UP flag is set.
func (a *AuthenticatorData) UserPresent() bool { return a.Flags&flagUP != 0 }

// UserVerified reports whether the UV flag is set.
func (a *AuthenticatorData) UserVerified() bool { return a.Flags&flagUV != 0 }

// BackupEligible reports whether the BE flag is set: the credential is a
// multi-device credential that may be synced or backed up.
func (a *AuthenticatorData) BackupEligible() bool { return a.Flags&flagBE != 0 }

// BackedUp reports whether the BS flag is set: the credential is currently
// backed up.
func (a *AuthenticatorData) BackedUp() bool { return a.Flags&flagBS != 0 }

// ParseAuthenticatorData parses authenticator data (§6.1):
//
//	rpIdHash (32) | flags (1) | signCount (4, big-endian)
//	| attestedCredentialData (if AT) | extensions (CBOR map, if ED)
//
// It rejects data shorter than 37 bytes, BS without BE (§6.1.3), credential
// IDs longer than MaxCredentialIDLength, credential public keys this package
// cannot verify, extensions that are not a well-formed CBOR map, and any
// bytes after the last structure the flags announce. Extension outputs are
// checked for well-formedness but otherwise ignored, since this package
// requests no extensions.
func ParseAuthenticatorData(data []byte) (*AuthenticatorData, error) {
	if len(data) < 37 {
		return nil, fmt.Errorf("%w: %d bytes is shorter than the 37-byte minimum", errAuthData, len(data))
	}
	parsed := &AuthenticatorData{Flags: data[32], SignCount: binary.BigEndian.Uint32(data[33:37])}
	copy(parsed.RPIDHash[:], data[:32])
	rest := data[37:]

	if parsed.BackedUp() && !parsed.BackupEligible() {
		return nil, fmt.Errorf("%w: the backup state flag is set without backup eligibility", errAuthData)
	}

	if parsed.Flags&flagAT != 0 {
		credential, after, err := parseAttestedCredential(rest)
		if err != nil {
			return nil, err
		}
		parsed.Credential, rest = credential, after
	}

	if parsed.Flags&flagED != 0 {
		extensions, after, err := decodeCBORFirst(rest)
		if err != nil {
			return nil, fmt.Errorf("%w: extensions: %w", errAuthData, err)
		}
		if _, ok := extensions.(cborMap); !ok {
			return nil, fmt.Errorf("%w: extensions are not a map", errAuthData)
		}
		rest = after
	}

	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: %d trailing bytes", errAuthData, len(rest))
	}

	return parsed, nil
}

// parseAttestedCredential parses attested credential data (§6.5.1):
//
//	aaguid (16) | credentialIdLength (2, big-endian) | credentialId
//	| credentialPublicKey (COSE_Key, CBOR)
func parseAttestedCredential(data []byte) (*AttestedCredential, []byte, error) {
	if len(data) < 18 {
		return nil, nil, fmt.Errorf("%w: attested credential data is truncated", errAuthData)
	}
	credential := &AttestedCredential{}
	copy(credential.AAGUID[:], data[:16])
	length := int(binary.BigEndian.Uint16(data[16:18]))
	data = data[18:]
	if length == 0 || length > MaxCredentialIDLength {
		return nil, nil, fmt.Errorf("%w: credential ID length %d is outside 1 to %d", errAuthData, length, MaxCredentialIDLength)
	}
	if len(data) < length {
		return nil, nil, fmt.Errorf("%w: credential ID is truncated", errAuthData)
	}
	credential.ID = append([]byte(nil), data[:length]...)
	data = data[length:]

	value, rest, err := decodeCBORFirst(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: credential public key: %w", errAuthData, err)
	}
	key, err := publicKeyFrom(value)
	if err != nil {
		return nil, nil, err
	}
	credential.PublicKey = key
	credential.PublicKeyCOSE = append([]byte(nil), data[:len(data)-len(rest)]...)

	return credential, rest, nil
}
