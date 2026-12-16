// Package passkeystest provides a software authenticator for testing
// passkey registration and login end to end, without a browser.
//
// An [Authenticator] answers the options your passkey routes return the way a
// browser and a platform authenticator would, and returns the credential that
// the browser would send back, ready to post as JSON:
//
//	authenticator := passkeystest.New("http://localhost")
//
//	options := client.ActingAs(&user).GetJSON("/user/passkeys/options").AssertOK()
//	credential, err := authenticator.Register(options.Body)
//	if err != nil {
//		t.Fatal(err)
//	}
//	client.ActingAs(&user).PostJSON("/user/passkeys", map[string]any{"name": "Laptop", "credential": credential}).AssertCreated()
//
// Its fields change how it behaves, so tests can check how an application
// handles authenticators that misbehave, such as one that reports the user as
// unverified.
package passkeystest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"slices"
)

// COSE algorithms an [Authenticator] can create credentials for.
const (
	// ES256 is ECDSA with SHA-256 on the P-256 curve, which nearly every
	// authenticator uses.
	ES256 int64 = -7
	// EdDSA is Ed25519.
	EdDSA int64 = -8
	// RS256 is RSASSA-PKCS1-v1_5 with SHA-256 and a 2048-bit key, which
	// Windows Hello uses.
	RS256 int64 = -257
)

var (
	// ErrExcluded is returned by [Authenticator.Register] when the options
	// exclude a credential the authenticator already holds, which a browser
	// reports as an InvalidStateError.
	ErrExcluded = errors.New("passkeystest: the authenticator already holds an excluded credential")
	// ErrNoCredential is returned by [Authenticator.Login] when the
	// authenticator holds no credential the options allow.
	ErrNoCredential = errors.New("passkeystest: the authenticator holds no matching credential")
	// ErrAlgorithm is returned by [Authenticator.Register] when the options
	// don't list the authenticator's algorithm.
	ErrAlgorithm = errors.New("passkeystest: the options don't accept the authenticator's algorithm")
)

// Authenticator is a software authenticator and the browser around it. It
// keeps every credential it creates, as a platform authenticator keeps
// discoverable credentials. An Authenticator is not safe for concurrent use.
type Authenticator struct {
	// Origin is the origin the browser reports, such as
	// https://example.com. It must be one the application allows.
	Origin string
	// Algorithm is the algorithm of credentials Register creates: [ES256],
	// [EdDSA], or [RS256].
	Algorithm int64
	// Format is the attestation statement format of new credentials:
	// "none", or "packed" for self attestation, which a browser sends when
	// it ignores a request for attestation "none".
	Format string
	// AAGUID identifies the authenticator's model in new credentials.
	AAGUID [16]byte
	// UserPresent and UserVerified set the UP and UV flags. Clear them to
	// act like an authenticator that skipped the user's gesture or their
	// fingerprint or PIN.
	UserPresent, UserVerified bool
	// BackupEligible and BackedUp set the BE and BS flags of new
	// credentials, as a synced passkey has both.
	BackupEligible, BackedUp bool
	// Counter makes credentials count their signatures, as security keys do.
	// Without it, they always report 0, as synced passkeys do.
	Counter bool
	// RPID, when set, replaces the relying party ID that authenticator data
	// is scoped to, to act like an authenticator answering for another site.
	RPID string
	// CrossOrigin reports the ceremony as running in a cross-origin iframe.
	CrossOrigin bool
	// Credentials lists the credentials the authenticator holds, oldest
	// first.
	Credentials []*Credential
}

// Credential is a credential an [Authenticator] holds.
type Credential struct {
	// ID is the credential ID.
	ID []byte
	// RPID is the relying party ID the credential is scoped to.
	RPID string
	// UserHandle is the user handle the relying party registered it with.
	UserHandle []byte
	// Algorithm is the credential's COSE algorithm.
	Algorithm int64
	// SignCount is the last signature counter the credential reported.
	SignCount uint32
	// BackupEligible and BackedUp are the credential's BE and BS flags.
	BackupEligible, BackedUp bool

	key crypto.Signer
}

// Response is the PublicKeyCredential a browser returns, which encodes as JSON
// the way the browser's toJSON method does.
type Response struct {
	// ID is the credential ID.
	ID []byte
	// ClientDataJSON is the client data the browser collected.
	ClientDataJSON []byte
	// AttestationObject is the attestation object of a registration.
	AttestationObject []byte
	// AuthenticatorData is the authenticator data. Changing it after
	// Register leaves AttestationObject unchanged.
	AuthenticatorData []byte
	// Signature is the signature of a login.
	Signature []byte
	// UserHandle is the user handle of a login.
	UserHandle []byte
	// Transports lists how the browser reached the authenticator.
	Transports []string
}

// New returns an authenticator whose browser reports origin. It creates ES256
// credentials with "none" attestation, verifies the user, and acts like a
// synced passkey provider: credentials are backed up and have no counter.
func New(origin string) *Authenticator {
	return &Authenticator{
		Origin:         origin,
		Algorithm:      ES256,
		Format:         "none",
		UserPresent:    true,
		UserVerified:   true,
		BackupEligible: true,
		BackedUp:       true,
	}
}

// creationOptions is PublicKeyCredentialCreationOptionsJSON.
type creationOptions struct {
	RP struct {
		ID string `json:"id"`
	} `json:"rp"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Challenge        string `json:"challenge"`
	PubKeyCredParams []struct {
		Alg int64 `json:"alg"`
	} `json:"pubKeyCredParams"`
	ExcludeCredentials []descriptor `json:"excludeCredentials"`
}

// requestOptions is PublicKeyCredentialRequestOptionsJSON.
type requestOptions struct {
	Challenge        string       `json:"challenge"`
	RPID             string       `json:"rpId"`
	AllowCredentials []descriptor `json:"allowCredentials"`
}

type descriptor struct {
	ID string `json:"id"`
}

// Register creates a credential for the creation options in options, as
// navigator.credentials.create does, and returns the browser's response.
// options may be the JSON a route returned (a string or []byte, either the
// options themselves or an object holding them under "options"), or any
// value that encodes as that JSON.
func (a *Authenticator) Register(options any) (*Response, error) {
	var opts creationOptions
	if err := decodeOptions(options, &opts); err != nil {
		return nil, err
	}
	rpID, err := a.rpID(opts.RP.ID)
	if err != nil {
		return nil, err
	}
	for _, excluded := range opts.ExcludeCredentials {
		if a.find(rpID, excluded.ID) != nil {
			return nil, ErrExcluded
		}
	}
	if !slices.ContainsFunc(opts.PubKeyCredParams, func(p struct {
		Alg int64 `json:"alg"`
	}) bool {
		return p.Alg == a.Algorithm
	}) {
		return nil, ErrAlgorithm
	}
	handle, err := decode(opts.User.ID)
	if err != nil {
		return nil, fmt.Errorf("passkeystest: the user ID: %w", err)
	}

	key, cose, err := generate(a.Algorithm)
	if err != nil {
		return nil, err
	}
	credential := &Credential{
		ID: random(16), RPID: rpID, UserHandle: handle, Algorithm: a.Algorithm,
		BackupEligible: a.BackupEligible, BackedUp: a.BackedUp, key: key,
	}

	clientData, err := a.clientData("webauthn.create", opts.Challenge)
	if err != nil {
		return nil, err
	}
	attested := binary.BigEndian.AppendUint16(a.AAGUID[:], uint16(len(credential.ID)))
	attested = append(append(attested, credential.ID...), cose...)
	authData := a.authenticatorData(credential, 0x40, attested)

	statement := cborMap{}
	if a.Format != "none" {
		hash := sha256.Sum256(clientData)
		signature, err := sign(key, a.Algorithm, append(slices.Clone(authData), hash[:]...))
		if err != nil {
			return nil, err
		}
		statement = cborMap{"alg": a.Algorithm, "sig": signature}
	}
	a.Credentials = append(a.Credentials, credential)

	return &Response{
		ID:                credential.ID,
		ClientDataJSON:    clientData,
		AttestationObject: encodeCBOR(cborMap{"fmt": a.Format, "attStmt": statement, "authData": authData}),
		AuthenticatorData: authData,
		Transports:        []string{"hybrid", "internal"},
	}, nil
}

// Login signs the request options in options with a credential, as
// navigator.credentials.get does, and returns the browser's response. When
// the options allow particular credentials, it uses the newest one it holds.
// Otherwise it uses its newest credential for the relying party, as when the
// user picks a passkey. options takes the same forms as in
// [Authenticator.Register].
func (a *Authenticator) Login(options any) (*Response, error) {
	var opts requestOptions
	if err := decodeOptions(options, &opts); err != nil {
		return nil, err
	}
	rpID, err := a.rpID(opts.RPID)
	if err != nil {
		return nil, err
	}

	for _, credential := range slices.Backward(a.Credentials) {
		if credential.RPID != rpID {
			continue
		}
		allowed := len(opts.AllowCredentials) == 0 || slices.ContainsFunc(opts.AllowCredentials, func(d descriptor) bool {
			return d.ID == base64.RawURLEncoding.EncodeToString(credential.ID)
		})
		if allowed {
			return a.LoginWith(credential, options)
		}
	}

	return nil, ErrNoCredential
}

// LoginWith signs the request options in options with credential, whether
// or not the options allow it.
func (a *Authenticator) LoginWith(credential *Credential, options any) (*Response, error) {
	var opts requestOptions
	if err := decodeOptions(options, &opts); err != nil {
		return nil, err
	}
	clientData, err := a.clientData("webauthn.get", opts.Challenge)
	if err != nil {
		return nil, err
	}
	if a.Counter {
		credential.SignCount++
	}
	authData := a.authenticatorData(credential, 0, nil)
	hash := sha256.Sum256(clientData)
	signature, err := sign(credential.key, credential.Algorithm, append(slices.Clone(authData), hash[:]...))
	if err != nil {
		return nil, err
	}

	return &Response{
		ID:                credential.ID,
		ClientDataJSON:    clientData,
		AuthenticatorData: authData,
		Signature:         signature,
		UserHandle:        credential.UserHandle,
	}, nil
}

// MarshalJSON encodes r as the browser's PublicKeyCredential.toJSON does: a
// RegistrationResponseJSON when r has an attestation object, and an
// AuthenticationResponseJSON otherwise.
func (r *Response) MarshalJSON() ([]byte, error) {
	encode := base64.RawURLEncoding.EncodeToString
	response := map[string]any{"clientDataJSON": encode(r.ClientDataJSON), "authenticatorData": encode(r.AuthenticatorData)}
	if r.AttestationObject != nil {
		response["attestationObject"] = encode(r.AttestationObject)
		response["transports"] = r.Transports
	} else {
		response["signature"] = encode(r.Signature)
		if r.UserHandle != nil {
			response["userHandle"] = encode(r.UserHandle)
		}
	}

	return json.Marshal(map[string]any{
		"id":                      encode(r.ID),
		"rawId":                   encode(r.ID),
		"type":                    "public-key",
		"authenticatorAttachment": "platform",
		"clientExtensionResults":  map[string]any{},
		"response":                response,
	})
}

// rpID returns the RP ID the authenticator scopes a credential to: the
// options' RP ID, or else the origin's host, as browsers use when the options
// name none.
func (a *Authenticator) rpID(fromOptions string) (string, error) {
	if fromOptions != "" {
		return fromOptions, nil
	}
	origin, err := url.Parse(a.Origin)
	if err != nil || origin.Hostname() == "" {
		return "", fmt.Errorf("passkeystest: the origin %q has no host", a.Origin)
	}

	return origin.Hostname(), nil
}

func (a *Authenticator) find(rpID, id string) *Credential {
	for _, credential := range a.Credentials {
		if credential.RPID == rpID && base64.RawURLEncoding.EncodeToString(credential.ID) == id {
			return credential
		}
	}

	return nil
}

func (a *Authenticator) clientData(ceremony, challenge string) ([]byte, error) {
	if challenge == "" {
		return nil, errors.New("passkeystest: the options have no challenge")
	}

	return json.Marshal(struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}{ceremony, challenge, a.Origin, a.CrossOrigin})
}

// authenticatorData returns rpIdHash | flags | signCount | attested.
func (a *Authenticator) authenticatorData(credential *Credential, flags byte, attested []byte) []byte {
	if a.UserPresent {
		flags |= 0x01
	}
	if a.UserVerified {
		flags |= 0x04
	}
	if credential.BackupEligible {
		flags |= 0x08
	}
	if credential.BackedUp {
		flags |= 0x10
	}
	rpID := credential.RPID
	if a.RPID != "" {
		rpID = a.RPID
	}
	hash := sha256.Sum256([]byte(rpID))
	data := append(hash[:], flags)
	data = binary.BigEndian.AppendUint32(data, credential.SignCount)

	return append(data, attested...)
}

// generate returns a new key for algorithm and its COSE_Key encoding.
func generate(algorithm int64) (crypto.Signer, []byte, error) {
	switch algorithm {
	case ES256:
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, nil, err
		}
		point, err := key.PublicKey.Bytes()
		if err != nil {
			return nil, nil, err
		}

		return key, encodeCBOR(cborMap{1: 2, 3: ES256, -1: 1, -2: point[1:33], -3: point[33:]}), nil
	case EdDSA:
		public, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, nil, err
		}

		return key, encodeCBOR(cborMap{1: 1, 3: EdDSA, -1: 6, -2: []byte(public)}), nil
	case RS256:
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return nil, nil, err
		}
		exponent := big32(key.E)

		return key, encodeCBOR(cborMap{1: 3, 3: RS256, -1: key.N.Bytes(), -2: exponent}), nil
	}

	return nil, nil, fmt.Errorf("passkeystest: unsupported algorithm %d", algorithm)
}

func sign(key crypto.Signer, algorithm int64, message []byte) ([]byte, error) {
	if algorithm == EdDSA {
		return key.Sign(rand.Reader, message, crypto.Hash(0))
	}
	digest := sha256.Sum256(message)
	if algorithm == ES256 {
		return ecdsa.SignASN1(rand.Reader, key.(*ecdsa.PrivateKey), digest[:])
	}

	return key.Sign(rand.Reader, digest[:], crypto.SHA256)
}

// big32 encodes a positive int as a big-endian integer without leading zeros.
func big32(n int) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(n))
	for len(out) > 1 && out[0] == 0 {
		out = out[1:]
	}

	return out
}

func decodeOptions(options any, into any) error {
	var raw []byte
	switch v := options.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	default:
		var err error
		if raw, err = json.Marshal(options); err != nil {
			return fmt.Errorf("passkeystest: encoding the options: %w", err)
		}
	}
	var wrapped struct {
		Options jsontext.Value `json:"options"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && len(wrapped.Options) > 0 {
		raw = wrapped.Options
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("passkeystest: decoding the options: %w", err)
	}

	return nil
}

func decode(text string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(text)
}

func random(n int) []byte {
	out := make([]byte, n)
	_, _ = rand.Read(out)

	return out
}
