package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
)

// COSE algorithm identifiers (RFC 9053, and RFC 8812 for RS256) that this
// package verifies. Relying parties list them in pubKeyCredParams
// (§5.4) in order of preference.
const (
	// ES256 is ECDSA with SHA-256 on the P-256 curve.
	ES256 int64 = -7
	// EdDSA is EdDSA, which WebAuthn authenticators use with Ed25519.
	EdDSA int64 = -8
	// RS256 is RSASSA-PKCS1-v1_5 with SHA-256.
	RS256 int64 = -257
)

// Algorithms lists the algorithms this package supports, in the order a
// relying party should prefer them.
var Algorithms = []int64{ES256, EdDSA, RS256}

// COSE key parameters (RFC 9052 §7.1, RFC 9053 §7).
const (
	coseKty = 1
	coseAlg = 3

	coseCrv = -1 // EC2 and OKP curve
	coseX   = -2 // EC2 and OKP x-coordinate
	coseY   = -3 // EC2 y-coordinate
	coseN   = -1 // RSA modulus
	coseE   = -2 // RSA public exponent

	ktyOKP = 1
	ktyEC2 = 2
	ktyRSA = 3

	crvP256    = 1
	crvEd25519 = 6
)

// RSA keys must be at least 2048 bits, as NIST SP 800-131A requires, and at
// most 8192 bits so verifying a hostile key's signature stays cheap.
const (
	minRSABits = 2048
	maxRSABits = 8192
)

var errKey = errors.New("unsupported or malformed credential public key")

// PublicKey is a credential public key parsed from its COSE_Key encoding
// (§6.5.1.1).
type PublicKey struct {
	// Algorithm is the COSE algorithm the key signs with: ES256, EdDSA, or
	// RS256.
	Algorithm int64
	key       crypto.PublicKey
}

// ParsePublicKey parses a COSE_Key that must hold exactly one CBOR map and
// nothing after it, such as one stored after registration.
func ParsePublicKey(cose []byte) (*PublicKey, error) {
	value, err := decodeCBOR(cose)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errKey, err)
	}

	return publicKeyFrom(value)
}

// publicKeyFrom checks a decoded COSE_Key and returns the key it holds. The
// key type, algorithm, and curve must agree, and the key material must have
// the exact sizes the algorithm uses. Parameters this package does not use,
// such as kid, are ignored, as RFC 9052 §7 allows.
func publicKeyFrom(value any) (*PublicKey, error) {
	key, ok := value.(cborMap)
	if !ok {
		return nil, fmt.Errorf("%w: not a map", errKey)
	}
	kty, ok := key[int64(coseKty)].(int64)
	if !ok {
		return nil, fmt.Errorf("%w: missing kty", errKey)
	}
	alg, ok := key[int64(coseAlg)].(int64)
	if !ok {
		// §6.5.1.1: the COSE_Key MUST contain the alg parameter.
		return nil, fmt.Errorf("%w: missing alg", errKey)
	}

	switch {
	case alg == ES256 && kty == ktyEC2:
		return ec2Key(key)
	case alg == EdDSA && kty == ktyOKP:
		return okpKey(key)
	case alg == RS256 && kty == ktyRSA:
		return rsaKey(key)
	}

	return nil, fmt.Errorf("%w: algorithm %d with key type %d", errKey, alg, kty)
}

// ec2Key returns a P-256 key. The point must be on the curve, which
// ecdsa.ParseUncompressedPublicKey checks.
func ec2Key(key cborMap) (*PublicKey, error) {
	if crv, _ := key[int64(coseCrv)].(int64); crv != crvP256 {
		return nil, fmt.Errorf("%w: ES256 needs the P-256 curve", errKey)
	}
	x, xOK := key[int64(coseX)].([]byte)
	y, yOK := key[int64(coseY)].([]byte)
	if !xOK || !yOK || len(x) != 32 || len(y) != 32 {
		return nil, fmt.Errorf("%w: P-256 coordinates must be 32 bytes each", errKey)
	}
	point := append(append([]byte{4}, x...), y...)
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errKey, err)
	}

	return &PublicKey{Algorithm: ES256, key: public}, nil
}

func okpKey(key cborMap) (*PublicKey, error) {
	if crv, _ := key[int64(coseCrv)].(int64); crv != crvEd25519 {
		return nil, fmt.Errorf("%w: EdDSA needs the Ed25519 curve", errKey)
	}
	x, ok := key[int64(coseX)].([]byte)
	if !ok || len(x) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: Ed25519 keys must be 32 bytes", errKey)
	}

	return &PublicKey{Algorithm: EdDSA, key: ed25519.PublicKey(x)}, nil
}

func rsaKey(key cborMap) (*PublicKey, error) {
	n, nOK := key[int64(coseN)].([]byte)
	e, eOK := key[int64(coseE)].([]byte)
	if !nOK || !eOK || len(n) == 0 || n[0] == 0 || len(e) == 0 || len(e) > 4 || e[0] == 0 {
		return nil, fmt.Errorf("%w: RSA parameters must be unsigned big-endian integers without leading zeros", errKey)
	}
	modulus := new(big.Int).SetBytes(n)
	if bits := modulus.BitLen(); bits < minRSABits || bits > maxRSABits {
		return nil, fmt.Errorf("%w: RSA keys must have %d to %d bits, not %d", errKey, minRSABits, maxRSABits, bits)
	}
	exponent := new(big.Int).SetBytes(e).Int64()
	if exponent < 3 || exponent%2 == 0 || exponent > 1<<31-1 {
		return nil, fmt.Errorf("%w: invalid RSA exponent", errKey)
	}

	return &PublicKey{Algorithm: RS256, key: &rsa.PublicKey{N: modulus, E: int(exponent)}}, nil
}

// Verify reports whether signature is the key's signature of message, as
// an authenticator signs authenticatorData || SHA-256(clientDataJSON)
// (§6.3.3). ES256 signatures are ASN.1 DER, which ecdsa.VerifyASN1 parses
// strictly. EdDSA signatures are the 64 raw bytes of RFC 8032, and
// ed25519.Verify rejects non-canonical encodings.
func (k *PublicKey) Verify(message, signature []byte) bool {
	switch key := k.key.(type) {
	case *ecdsa.PublicKey:
		digest := sha256.Sum256(message)

		return ecdsa.VerifyASN1(key, digest[:], signature)
	case ed25519.PublicKey:
		return ed25519.Verify(key, message, signature)
	case *rsa.PublicKey:
		digest := sha256.Sum256(message)

		return rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) == nil
	}

	return false
}
