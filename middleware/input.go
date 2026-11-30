package middleware

import (
	"slices"
	"strings"

	"go.laravel.com/web"
)

// passwordFields are never trimmed, since a password may begin or end with
// a space.
var passwordFields = []string{"password", "password_confirmation", "current_password"}

// TrimStrings trims leading and trailing whitespace from every string value in
// the request input. Password fields (password, password_confirmation, and
// current_password) at any nesting depth are never trimmed.
type TrimStrings struct {
	// Except lists additional field dot paths to leave untrimmed, such as
	// "profile.bio".
	Except []string
}

// Handle registers the string-trimming input transform on r and calls next.
func (m TrimStrings) Handle(r *web.Request, next web.Next) *web.Response {
	r.Transform(func(key string, value any) any {
		text, ok := value.(string)
		if !ok || isPasswordField(key) || slices.Contains(m.Except, key) {
			return value
		}

		return strings.TrimSpace(text)
	})

	return next(r)
}

func isPasswordField(key string) bool {
	leaf := key
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		leaf = key[i+1:]
	}

	return slices.Contains(passwordFields, leaf)
}

// ConvertEmptyStrings converts empty string values in the request input to
// nil so blank form fields are treated as missing rather than "".
type ConvertEmptyStrings struct {
	// Except lists field dot paths to preserve as empty strings, such as
	// "profile.bio".
	Except []string
}

// Handle registers the empty-string input transform on r and calls next.
func (m ConvertEmptyStrings) Handle(r *web.Request, next web.Next) *web.Response {
	r.Transform(func(key string, value any) any {
		if value != "" || slices.Contains(m.Except, key) {
			return value
		}

		return nil
	})

	return next(r)
}
