package middleware

import (
	"slices"
	"strings"
	"unicode"

	"go.laravel.com/web"
)

// passwordFields are never trimmed, since a password may begin or end with
// a space.
var passwordFields = []string{"password", "password_confirmation", "current_password"}

// TrimStrings trims leading and trailing whitespace, and invisible characters
// such as zero-width spaces, from every string value in the request input.
// Password fields (password, password_confirmation, and current_password) at
// any nesting depth are never trimmed.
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

		return strings.TrimFunc(text, isBlank)
	})

	return next(r)
}

// isBlank reports whether r is whitespace or an invisible character, such as
// a zero-width space or a byte order mark, that pasted text often carries.
func isBlank(r rune) bool {
	return unicode.IsSpace(r) || unicode.Is(invisible, r)
}

// invisible holds the invisible characters that TrimStrings removes along
// with whitespace.
var invisible = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x00AD, 0x00AD, 1}, {0x034F, 0x034F, 1}, {0x061C, 0x061C, 1},
		{0x115F, 0x1160, 1}, {0x17B4, 0x17B5, 1}, {0x180E, 0x180E, 1},
		{0x200B, 0x200F, 1}, {0x2060, 0x2065, 1}, {0x206A, 0x206F, 1},
		{0x2800, 0x2800, 1}, {0x3164, 0x3164, 1}, {0xFEFF, 0xFEFF, 1},
		{0xFFA0, 0xFFA0, 1},
	},
	R32: []unicode.Range32{
		{0x1D159, 0x1D159, 1}, {0x1D173, 0x1D17A, 1}, {0xE0020, 0xE0020, 1},
	},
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
