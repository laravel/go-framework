// Package webauthn verifies WebAuthn registration and authentication
// ceremonies, following Web Authentication Level 3
// (https://www.w3.org/TR/webauthn-3/). Section references in this package
// (such as §7.1) point into that specification.
//
// The package is deliberately small. It verifies what a relying party needs
// for passkeys and nothing more:
//
//   - the "none" attestation statement format only, so it never evaluates
//     attestation trust paths or certificates
//   - ES256 (P-256), EdDSA (Ed25519), and RS256 credential public keys
//   - same-origin ceremonies only (crossOrigin false or absent)
//
// Everything is parsed strictly: a minimal CBOR decoder that accepts only the
// data types WebAuthn uses, exact key sizes, and no trailing bytes anywhere.
// Errors describe the failure for server logs. They are not meant to be shown
// to the person completing the ceremony.
//
// The package keeps no state. Generating and storing challenges, looking up
// credentials, and checking that a credential belongs to the right user are
// the caller's job.
package webauthn
