package passkeys

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"unicode/utf8"

	"go.laravel.com/auth"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/web"

	"go.laravel.com/internal/webauthn"
)

// maxUserHandle is the longest user handle WebAuthn allows (§5.4.3).
const maxUserHandle = 64

// RegistrationOptions returns the options for registering a new passkey for
// user, as JSON for the browser's
// PublicKeyCredential.parseCreationOptionsFromJSON:
//
//	{"options": {"rp": {...}, "user": {...}, "challenge": "...", ...}}
//
// The options ask for a discoverable credential with user verification and no
// attestation, and exclude the passkeys user already has, so the browser
// won't register the same authenticator twice. On routes without a session,
// the response also holds a challenge_id, which the client sends back to
// [Register].
//
// RegistrationOptions panics if user's PasskeyUserHandle is empty or longer
// than 64 bytes.
func RegistrationOptions[U User](r *web.Request, user *U) *web.Response {
	cfg := configOf(r)
	handle := (*user).PasskeyUserHandle()
	if handle == "" || len(handle) > maxUserHandle {
		panic("passkeys: PasskeyUserHandle must return 1 to 64 bytes")
	}
	existing, err := For(r, user)
	if err != nil {
		return web.Fail(err)
	}
	challenge, challengeID, err := issue(r, cfg, registration, (*user).AuthIdentifier())
	if err != nil {
		return web.Fail(err)
	}

	params := make([]map[string]any, 0, len(webauthn.Algorithms))
	for _, alg := range webauthn.Algorithms {
		params = append(params, map[string]any{"type": "public-key", "alg": alg})
	}

	return optionsResponse(challengeID, map[string]any{
		"rp": map[string]any{"id": cfg.RelyingPartyID, "name": cfg.RelyingPartyName},
		"user": map[string]any{
			"id":          encode([]byte(handle)),
			"name":        (*user).PasskeyUsername(),
			"displayName": (*user).PasskeyDisplayName(),
		},
		"challenge":          encode(challenge),
		"pubKeyCredParams":   params,
		"timeout":            cfg.Timeout.Milliseconds(),
		"excludeCredentials": descriptors(existing),
		"authenticatorSelection": map[string]any{
			"residentKey":        "required",
			"requireResidentKey": true,
			"userVerification":   "required",
		},
		"attestation": "none",
	})
}

// Register verifies the browser's response to [RegistrationOptions], which
// the request body holds as JSON in its credential field, and saves the new
// passkey to user's account under name. It dispatches [Registered] and
// returns the passkey. An empty name falls back to the authenticator's name,
// such as "Apple Passwords", or else "Passkey".
//
// Register fails with [ErrExpired] when no registration is pending for user,
// and with [ErrInvalid] when the response fails verification or the passkey
// is already registered. Names longer than 255 characters fail validation on
// the name field.
func Register[U User](r *web.Request, user *U, name string) (*Passkey, error) {
	if utf8.RuneCountInString(name) > 255 {
		return nil, &web.InputError{Fields: validation.Errors{{Field: "name", Messages: []string{"The name may not be greater than 255 characters."}}}}
	}
	if outcome, faked := fakeOf(r); faked {
		if outcome.err != nil {
			return nil, outcome.err
		}

		return store(r, user, name, &webauthn.Credential{ID: []byte(rand.Text()), PublicKey: []byte{}}, nil)
	}

	cfg := configOf(r)
	body, err := readBody(r)
	if err != nil {
		return nil, err
	}
	challenge, err := consume(r, cfg, registration, (*user).AuthIdentifier(), body.ChallengeID)
	if err != nil {
		return nil, err
	}
	response := body.Credential.Response
	if response.AttestationObject == "" {
		return nil, rejected(ErrInvalid, errReason("the response is not a registration"))
	}
	clientData, err1 := decode(response.ClientDataJSON)
	attestation, err2 := decode(response.AttestationObject)
	if err := errors.Join(err1, err2); err != nil {
		return nil, rejected(ErrInvalid, err)
	}

	credential, err := webauthn.VerifyRegistration(cfg.ceremony(challenge), clientData, attestation)
	if err != nil {
		return nil, rejected(ErrInvalid, err)
	}
	if rawID, err := decode(body.Credential.RawID); err != nil || !bytes.Equal(rawID, credential.ID) {
		return nil, rejected(ErrInvalid, errReason("rawId does not match the attested credential ID"))
	}
	// §7.1 step 26: a credential ID registered to anyone must not be
	// registered again.
	if taken, err := model.Query[Passkey]().WhereEq("credential_id", credential.ID).Exists(r); err != nil {
		return nil, err
	} else if taken {
		return nil, rejected(ErrInvalid, errReason("the credential ID is already registered"))
	}

	return store(r, user, name, credential, response.Transports)
}

// store saves a verified credential and dispatches Registered.
func store[U User](ctx context.Context, user *U, name string, credential *webauthn.Credential, transports []string) (*Passkey, error) {
	passkey := Passkey{
		UserID:         (*user).AuthIdentifier(),
		CredentialID:   credential.ID,
		PublicKey:      credential.PublicKey,
		SignCount:      int64(credential.SignCount),
		Transports:     db.NewJSON(knownTransports(transports)),
		AAGUID:         formatUUID(credential.AAGUID),
		BackupEligible: credential.BackupEligible,
		BackedUp:       credential.BackedUp,
	}
	passkey.Name = cmp.Or(name, passkey.Authenticator(), "Passkey")
	if err := model.Create(ctx, &passkey); err != nil {
		return nil, err
	}
	if err := event.Dispatch(ctx, Registered[U]{User: *user, Passkey: passkey}); err != nil {
		return nil, err
	}

	return &passkey, nil
}

// LoginOptions returns the options for logging in with a passkey, as JSON for
// the browser's PublicKeyCredential.parseRequestOptionsFromJSON. The options
// allow any of the user's passkeys for your relying party ID, so the browser
// lets the user pick one without entering a username, including from the
// autofill menu of a username field (conditional mediation). On routes
// without a session, the response also holds a challenge_id, which the
// client sends back to [Login].
func LoginOptions(r *web.Request) *web.Response {
	cfg := configOf(r)
	challenge, challengeID, err := issue(r, cfg, login, "")
	if err != nil {
		return web.Fail(err)
	}

	return optionsResponse(challengeID, requestOptions(cfg, challenge, []map[string]any{}))
}

// Login verifies the browser's response to [LoginOptions], which the request
// body holds as JSON in its credential field, and returns the user who owns
// the passkey. It finds the user through the application's auth.Users, so a
// user that Users omits, such as a suspended one, can't log in. It dispatches
// [Verified] but does not log the user in: call auth.Login, as after social
// login.
//
// Login fails with [ErrExpired] when no login is pending, [ErrUnknown] when
// no account has the passkey or Users doesn't return its owner, and
// [ErrInvalid] when the response fails verification, including a response
// without the user handle that a login without a username requires.
func Login[U User](r *web.Request) (*U, error) {
	if outcome, faked := fakeOf(r); faked {
		if outcome.err != nil {
			return nil, outcome.err
		}
		user, ok := outcome.user.(*U)
		if !ok {
			panic("passkeys: Fake was given a different user type than Login")
		}

		return user, nil
	}

	cfg := configOf(r)
	body, err := readBody(r)
	if err != nil {
		return nil, err
	}
	challenge, err := consume(r, cfg, login, "", body.ChallengeID)
	if err != nil {
		return nil, err
	}

	return verify[U](r, cfg, challenge, body, nil)
}

// ConfirmOptions returns the options for confirming that user, who is logged
// in, is still present, such as before they change their email address or
// delete a passkey. They allow only user's own passkeys. On routes without a
// session, the response also holds a challenge_id, which the client sends
// back to [Confirm].
func ConfirmOptions[U User](r *web.Request, user *U) *web.Response {
	cfg := configOf(r)
	existing, err := For(r, user)
	if err != nil {
		return web.Fail(err)
	}
	challenge, challengeID, err := issue(r, cfg, confirmation, (*user).AuthIdentifier())
	if err != nil {
		return web.Fail(err)
	}

	return optionsResponse(challengeID, requestOptions(cfg, challenge, descriptors(existing)))
}

// Confirm verifies the browser's response to [ConfirmOptions], which the
// request body holds as JSON in its credential field, against user's own
// passkeys, and dispatches [Verified]. On routes with a session, it also
// records the confirmation for user, which [RequireConfirmation] and
// [Confirmed] check. On routes without one, nothing records it, so the
// caller acts on the result itself.
//
// Confirm fails with [ErrExpired] when no confirmation is pending for user,
// [ErrUnknown] when the passkey isn't one of user's, and [ErrInvalid] when the
// response fails verification.
func Confirm[U User](r *web.Request, user *U) error {
	if outcome, faked := fakeOf(r); faked {
		if outcome.err == nil {
			markConfirmed(r, user)
		}

		return outcome.err
	}

	cfg := configOf(r)
	body, err := readBody(r)
	if err != nil {
		return err
	}
	challenge, err := consume(r, cfg, confirmation, (*user).AuthIdentifier(), body.ChallengeID)
	if err != nil {
		return err
	}
	if _, err := verify(r, cfg, challenge, body, user); err != nil {
		return err
	}
	markConfirmed(r, user)

	return nil
}

// verify checks an authentication response against the passkey it names,
// which must belong to owner when owner isn't nil, and returns the passkey's
// user after storing the passkey's new counter and backup state.
func verify[U User](r *web.Request, cfg Config, challenge []byte, body *credentialBody, owner *U) (*U, error) {
	response := body.Credential.Response
	if response.AttestationObject != "" || response.Signature == "" {
		return nil, rejected(ErrInvalid, errReason("the response is not an assertion"))
	}
	rawID, err1 := decode(body.Credential.RawID)
	clientData, err2 := decode(response.ClientDataJSON)
	authData, err3 := decode(response.AuthenticatorData)
	signature, err4 := decode(response.Signature)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, rejected(ErrInvalid, err)
	}
	if len(rawID) == 0 || len(rawID) > webauthn.MaxCredentialIDLength {
		return nil, rejected(ErrInvalid, errReason("the credential ID length is invalid"))
	}
	// §7.2 step 6: a login doesn't know the user beforehand, so the user
	// handle must be present and name the passkey's owner. A confirmation
	// knows the user, so the handle is optional there.
	if owner == nil && response.UserHandle == nil {
		return nil, rejected(ErrInvalid, errReason("the response has no user handle, which a login requires"))
	}

	var user *U
	err := db.Transaction(r, func(ctx context.Context) error {
		// Locking the passkey makes concurrent logins with it verify one at
		// a time, so each sees the counter the previous one stored.
		passkey, err := model.Query[Passkey]().WhereEq("credential_id", rawID).LockForUpdate().First(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return rejected(ErrUnknown, errReason("no passkey has this credential ID"))
		}
		if err != nil {
			return err
		}
		// §7.2 step 5: a confirmation accepts only the user's own passkeys.
		if owner != nil && passkey.UserID != (*owner).AuthIdentifier() {
			return rejected(ErrUnknown, errReason("the passkey belongs to another user"))
		}

		assertion, err := webauthn.VerifyAssertion(cfg.ceremony(challenge), webauthn.Stored{
			PublicKey:      passkey.PublicKey,
			SignCount:      uint32(passkey.SignCount),
			BackupEligible: passkey.BackupEligible,
		}, clientData, authData, signature)
		if err != nil {
			return rejected(ErrInvalid, err)
		}

		found, err := auth.FindUser[U](ctx, passkey.UserID)
		if err != nil {
			return err
		}
		if found == nil {
			return rejected(ErrUnknown, errReason("the application's users don't include the passkey's user"))
		}
		// §7.2 step 6: a user handle in the response must be the owner's.
		if response.UserHandle != nil {
			handle, err := decode(*response.UserHandle)
			if err != nil || !bytes.Equal(handle, []byte((*found).PasskeyUserHandle())) {
				return rejected(ErrInvalid, errReason("the user handle does not match the passkey's user"))
			}
		}

		// A synced passkey's counter may go backward (see
		// webauthn.Assertion.SignCountRegressed), so keep the highest one.
		stored := passkey.SignCount
		if err := model.Update(ctx, &passkey, db.Values{
			"sign_count": max(int64(assertion.SignCount), stored), "backed_up": assertion.BackedUp, "last_used_at": date.Now(ctx),
		}); err != nil {
			return err
		}
		user = found
		if assertion.SignCountRegressed {
			if err := event.Dispatch(ctx, SignCountRegressed[U]{User: *found, Passkey: passkey, SignCount: assertion.SignCount}); err != nil {
				return err
			}
		}

		return event.Dispatch(ctx, Verified[U]{User: *found, Passkey: passkey})
	})
	if err != nil {
		return nil, err
	}

	return user, nil
}

// credentialBody is the request body of a ceremony's second request.
type credentialBody struct {
	// Credential is the browser's PublicKeyCredential.toJSON().
	Credential *struct {
		ID       string `json:"id"`
		RawID    string `json:"rawId"`
		Type     string `json:"type"`
		Response struct {
			ClientDataJSON    string   `json:"clientDataJSON"`
			AttestationObject string   `json:"attestationObject"`
			AuthenticatorData string   `json:"authenticatorData"`
			Signature         string   `json:"signature"`
			UserHandle        *string  `json:"userHandle"`
			Transports        []string `json:"transports"`
		} `json:"response"`
	} `json:"credential"`
	// ChallengeID names the challenge on routes without a session.
	ChallengeID string `json:"challenge_id"`
}

func readBody(r *web.Request) (*credentialBody, error) {
	body, err := r.JSON[credentialBody]()
	if web.StatusOf(err) == http.StatusBadRequest {
		return nil, rejected(ErrInvalid, err)
	}
	if err != nil {
		return nil, err
	}
	c := body.Credential
	if c == nil || c.Type != "public-key" || c.ID == "" || c.ID != c.RawID {
		return nil, rejected(ErrInvalid, errReason("the credential is missing or malformed"))
	}

	return &body, nil
}

func requestOptions(cfg Config, challenge []byte, allow []map[string]any) map[string]any {
	return map[string]any{
		"challenge":        encode(challenge),
		"timeout":          cfg.Timeout.Milliseconds(),
		"rpId":             cfg.RelyingPartyID,
		"allowCredentials": allow,
		"userVerification": "required",
	}
}

func optionsResponse(challengeID string, options map[string]any) *web.Response {
	body := map[string]any{"options": options}
	if challengeID != "" {
		body["challenge_id"] = challengeID
	}

	return web.JSON(body).WithHeader("Cache-Control", "no-store")
}

// descriptors returns PublicKeyCredentialDescriptorJSON for passkeys.
func descriptors(passkeys []Passkey) []map[string]any {
	out := make([]map[string]any, 0, len(passkeys))
	for _, p := range passkeys {
		descriptor := map[string]any{"type": "public-key", "id": encode(p.CredentialID)}
		if len(p.Transports.V) > 0 {
			descriptor["transports"] = p.Transports.V
		}
		out = append(out, descriptor)
	}

	return out
}

// knownTransports keeps the AuthenticatorTransport values WebAuthn defines
// (§5.8.4), once each, so a client can't store arbitrary strings.
func knownTransports(transports []string) []string {
	known := []string{"ble", "hybrid", "internal", "nfc", "smart-card", "usb"}
	out := []string{}
	for _, t := range transports {
		if slices.Contains(known, t) && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}

	return out
}

func encode(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// decode decodes base64url without padding, as toJSON encodes binary fields.
func decode(s string) ([]byte, error) {
	return base64.RawURLEncoding.Strict().DecodeString(s)
}
