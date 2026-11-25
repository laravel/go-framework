package middleware

import (
	"errors"
	"net/http"

	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// ValidateSignature answers with a 403 unless the request's URL carries a
// signature that matches it and hasn't expired. Generate such a URL with
// urls.SignedRoute and urls.TemporarySignedRoute. Without an
// application key, it fails with a server error.
type ValidateSignature struct {
	// Ignore names query parameters that may change without breaking the
	// signature, in addition to the application's own list.
	Ignore []string
}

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
