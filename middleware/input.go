package middleware

import (
	"slices"
	"strings"

	"go.laravel.com/web"
)

// passwordFields are never trimmed, since a password may begin or end with
// a space.
var passwordFields = []string{"password", "password_confirmation", "current_password"}

// TrimStrings removes the white space around every string in the request's
// input. Password fields are left as they were sent.
type TrimStrings struct {
	// Except lists more fields to leave alone, as dot paths such as
	// "profile.bio".
	Except []string
}

func (m TrimStrings) Handle(r *web.Request, next web.Next) *web.Response {
	r.Transform(func(key string, value any) any {
		text, ok := value.(string)
		if !ok || slices.Contains(passwordFields, key) || slices.Contains(m.Except, key) {
			return value
		}

		return strings.TrimSpace(text)
	})

	return next(r)
}

// ConvertEmptyStrings turns every empty string in the request's input into
// nil, so a field that a form left blank reads as missing instead of as "".
type ConvertEmptyStrings struct {
	// Except lists fields to leave alone, as dot paths such as
	// "profile.bio".
	Except []string
}

func (m ConvertEmptyStrings) Handle(r *web.Request, next web.Next) *web.Response {
	r.Transform(func(key string, value any) any {
		if value != "" || slices.Contains(m.Except, key) {
			return value
		}

		return nil
	})

	return next(r)
}
