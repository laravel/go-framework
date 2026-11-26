package middleware

import (
	"errors"
	"net/http"

	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// ValidateSignature rejects requests with 403 Forbidden unless the request URL
// carries a valid, unexpired signature produced by [urls.SignedRoute] or
// [urls.TemporarySignedRoute]. If no application key is configured, it fails
// the request with a server error.
type ValidateSignature struct {
	// Ignore lists query parameter names that may change without invalidating
	// the signature, in addition to the application's configured ignore list.
	Ignore []string
}

// Handle verifies r.URL with [urls.Verify] and forwards r to next when valid,
// or fails with 403 Forbidden when the signature is invalid or expired.
func (m ValidateSignature) Handle(r *web.Request, next web.Next) *web.Response {
	switch err := urls.Verify(r, r.URL, m.Ignore...); {
	case errors.Is(err, urls.ErrExpired):
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "This link has expired.", Err: err})
	case errors.Is(err, urls.ErrInvalidSignature):
		return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Invalid signature.", Err: err})
	case err != nil:
		return web.Fail(err)
	}

	return next(r)
}
