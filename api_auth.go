package laravel

import (
	"errors"
	"reflect"
	"strings"

	"go.laravel.com/middleware"
	"go.laravel.com/web"
)

// Build the API guard after the application has replaced any web middleware.
func (m *Middleware) configureAPI() (reflect.Type, string, error) {
	if !m.StatefulAPI && !m.Tokens {
		return nil, "", nil
	}

	type session interface {
		APIGuard(tokens bool, cookies web.Stack) (web.Middleware, reflect.Type)
	}
	var guard session
	var encrypt, start, csrf web.Middleware
	var reads web.Stack
	for _, mw := range m.Web {
		switch v := mw.(type) {
		case session:
			if guard != nil {
				return nil, "", errors.New("laravel: API authentication needs a single auth.Session in the web middleware group")
			}
			guard = v
		case middleware.EncryptCookies, *middleware.EncryptCookies:
			encrypt = mw
		case middleware.StartSession, *middleware.StartSession:
			start = mw
		case middleware.PreventStaleDatabaseReads, *middleware.PreventStaleDatabaseReads:
			reads.Append(mw)
		case middleware.ValidateCSRFToken, *middleware.ValidateCSRFToken:
			csrf = mw
		}
	}
	if guard == nil {
		return nil, "", errors.New("laravel: API authentication needs a user type: append auth.Session[models.User]{} to the web middleware group")
	}

	var cookies web.Stack
	if m.StatefulAPI {
		if encrypt == nil || start == nil || csrf == nil {
			return nil, "", errors.New("laravel: StatefulAPI needs EncryptCookies, StartSession, and ValidateCSRFToken in the web middleware group")
		}
		cookies = web.Stack{encrypt, start}
		cookies.Append(reads...)
		cookies.Append(csrf)
	}
	api, owner := guard.APIGuard(m.Tokens, cookies)
	m.API.Prepend(api)
	if !m.Tokens {
		return nil, "", nil
	}
	for _, c := range m.TokenPrefix {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/", c)) {
			return nil, "", errors.New("laravel: a token prefix may contain only ASCII letters, digits, and -._~+/")
		}
	}
	m.bareAuth, _ = guard.APIGuard(true, nil)

	return owner, m.TokenPrefix, nil
}
