package passkeys

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/date"
	"go.laravel.com/web"
)

// The ceremonies a challenge may be used for. A challenge issued for one is
// never accepted by another, so a login challenge cannot complete a
// confirmation.
const (
	registration = "registration"
	login        = "login"
	confirmation = "confirmation"
)

// A pending ceremony is a challenge waiting for the browser's response. It is
// kept in the session, or in the cache on routes without one.
type pending struct {
	// Challenge is the random challenge, base64url-encoded.
	Challenge string `json:"challenge"`
	// UserID is the AuthIdentifier of the user a registration or
	// confirmation was issued to, or "" for a login.
	UserID string `json:"user_id"`
	// ExpiresAt is when the challenge stops being accepted, in Unix seconds.
	ExpiresAt int64 `json:"expires_at"`
}

// issue starts a ceremony: it returns a new 32-byte challenge, kept for the
// user with ID userID until the configured timeout, and the ID a session-less
// client sends back with its response, or "" on routes with a session.
// WebAuthn asks for challenges of at least 16 random bytes (§13.4.3).
func issue(r *web.Request, cfg Config, kind, userID string) ([]byte, string, error) {
	challenge := make([]byte, 32)
	_, _ = rand.Read(challenge)
	p := pending{
		Challenge: base64.RawURLEncoding.EncodeToString(challenge),
		UserID:    userID,
		ExpiresAt: date.Now(r).Add(cfg.Timeout).Unix(),
	}

	if r.HasSession() {
		r.Session().Put(sessionKey(kind), p)

		return challenge, "", nil
	}

	id := rand.Text()
	if err := cache.Put(r, cacheKey(kind, id), p, cfg.Timeout); err != nil {
		return nil, "", err
	}

	return challenge, id, nil
}

// consume returns the challenge of the pending ceremony of kind for the user
// with ID userID, and forgets it, so each challenge is used at most once
// whether or not the response verifies. It returns ErrExpired when there is
// no such ceremony, it expired, or it was issued to another user.
//
// The session is not a lock: two requests carrying the same session cookie
// both read the challenge before either saves the session. So consuming a
// challenge also claims it in the cache, where only the first claim wins.
func consume(r *web.Request, cfg Config, kind, userID, challengeID string) ([]byte, error) {
	var p pending
	if r.HasSession() {
		var ok bool
		if p, ok = r.Session().Pull[pending](sessionKey(kind)); !ok {
			return nil, ErrExpired
		}
	} else {
		if challengeID == "" {
			return nil, ErrExpired
		}
		var ok bool
		var err error
		if p, ok, err = cache.Get[pending](r, cacheKey(kind, challengeID)); err != nil {
			return nil, err
		} else if !ok {
			return nil, ErrExpired
		}
		if err := cache.Forget(r, cacheKey(kind, challengeID)); err != nil {
			return nil, err
		}
	}

	challenge, err := base64.RawURLEncoding.DecodeString(p.Challenge)
	if err != nil || len(challenge) != 32 {
		return nil, ErrExpired
	}
	if date.Now(r).Unix() >= p.ExpiresAt {
		return nil, rejected(ErrExpired, errReason("the challenge expired"))
	}
	if subtle.ConstantTimeCompare([]byte(p.UserID), []byte(userID)) != 1 {
		return nil, rejected(ErrExpired, errReason("the challenge was issued to another user"))
	}

	digest := sha256.Sum256(challenge)
	claimed, err := cache.Add(r, "passkeys:used:"+hex.EncodeToString(digest[:]), true, cfg.Timeout+time.Minute)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, rejected(ErrExpired, errReason("the challenge was already used"))
	}

	return challenge, nil
}

func sessionKey(kind string) string {
	return "_passkeys." + kind
}

func cacheKey(kind, id string) string {
	return "passkeys:" + kind + ":" + id
}

// errReason is a reason a ceremony failed, for logs.
type errReason string

func (e errReason) Error() string { return string(e) }
