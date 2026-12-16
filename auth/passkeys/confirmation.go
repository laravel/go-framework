package passkeys

import (
	"cmp"
	"net/http"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/date"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// confirmedKey is the session key holding the last confirmation.
const confirmedKey = "auth.passkey_confirmed"

// confirmed is who confirmed in a session, and when.
type confirmed struct {
	// UserID is the AuthIdentifier of the user who confirmed.
	UserID string `json:"user_id"`
	// At is when they confirmed, in Unix seconds.
	At int64 `json:"at"`
}

// DefaultConfirmationTimeout is how long a confirmation lasts when
// [RequireConfirmation] doesn't say: three hours, like Laravel's password
// confirmation.
const DefaultConfirmationTimeout = 3 * time.Hour

// ErrConfirmationRequired is the HTTP 423 error [RequireConfirmation] fails
// with when the user hasn't confirmed recently and the request expects JSON,
// or the application has no route named "passkeys.confirm".
var ErrConfirmationRequired error = &web.Error{Status: http.StatusLocked, Message: "Passkey confirmation required."}

// Confirmed reports whether the logged-in user confirmed with [Confirm] in
// this session within the last within. A confirmation belongs to the user who
// made it, so it doesn't carry over to another user who logs in with the same
// session. Confirmed is always false on routes without a session, since there
// is nowhere to keep a confirmation.
func Confirmed(r *web.Request, within time.Duration) bool {
	if !r.HasSession() {
		return false
	}
	last, ok := r.Session().Value[confirmed](confirmedKey)
	id := auth.ID(r)

	return ok && id != "" && last.UserID == id && date.Now(r).Sub(time.Unix(last.At, 0)) < within
}

// RequireConfirmation is a middleware for routes that change sensitive
// settings, such as deleting a passkey. It lets the request through when the
// user confirmed with [Confirm] in the last Timeout, three hours by default.
// Otherwise browsers redirect to the route named "passkeys.confirm", which
// returns them to the page they asked for after they confirm, and JSON
// requests fail with [ErrConfirmationRequired]:
//
//	route.Middleware(passkeys.RequireConfirmation{}).Delete("/user/passkeys/{passkey}", userpasskeys.Destroy)
//
// Confirmations live in the session, so on routes without one, such as API
// routes, RequireConfirmation never lets a request through.
type RequireConfirmation struct {
	// Timeout is how long a confirmation lasts. Zero means
	// DefaultConfirmationTimeout.
	Timeout time.Duration
}

// Handle checks for a recent confirmation before calling next.
func (m RequireConfirmation) Handle(r *web.Request, next web.Next) *web.Response {
	if Confirmed(r, cmp.Or(m.Timeout, DefaultConfirmationTimeout)) {
		return next(r)
	}
	if r.ExpectsJSON() || !r.HasSession() || !urls.Has(r, "passkeys.confirm") {
		return web.Fail(ErrConfirmationRequired)
	}
	if r.Method == http.MethodGet {
		// auth.RedirectIntended reads the same key after confirming.
		r.Session().Put("url.intended", r.FullURL())
	}

	return web.RedirectRoute("passkeys.confirm")
}

func markConfirmed[U User](r *web.Request, user *U) {
	if r.HasSession() {
		r.Session().Put(confirmedKey, confirmed{UserID: (*user).AuthIdentifier(), At: date.Now(r).Unix()})
	}
}
