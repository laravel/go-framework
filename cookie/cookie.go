// Package cookie constructs and encrypts HTTP cookies for responses.
//
// Each constructor returns a standard [*http.Cookie] that you attach to a
// response with [go.laravel.com/web.Response.WithCookie]:
//
//	return web.Text("Saved").WithCookie(cookie.New("theme", "dark", 30*24*time.Hour))
//
// [New], [Session], [Forever], and [Forget] all mark cookies as HttpOnly so
// client-side JavaScript cannot read them. When Laravel sends a response, each
// cookie inherits the session cookie's Path, Domain, Secure, and SameSite
// attributes unless you set them explicitly. In most cases, you only need to
// specify the name, value, and lifetime.
//
// The [go.laravel.com/middleware.EncryptCookies] middleware, included in the
// web middleware group, encrypts outgoing cookie values with [Encrypt] and
// decrypts incoming cookies with [Decrypt].
package cookie

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.laravel.com/crypt"
)

// New returns an HttpOnly cookie that the browser keeps for lifetime. A
// non-positive lifetime produces a session cookie that lasts until the browser
// closes; positive durations shorter than one second are rounded up to one
// second.
func New(name, value string, lifetime time.Duration) *http.Cookie {
	cookie := Session(name, value)
	if lifetime > 0 {
		cookie.MaxAge = max(int(lifetime/time.Second), 1)
	}

	return cookie
}

// Session returns an HttpOnly cookie that lasts until the visitor closes their
// browser.
func Session(name, value string) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, HttpOnly: true}
}

// Forever returns an HttpOnly cookie that the browser keeps for 400 days, the
// longest lifetime browsers allow.
func Forever(name, value string) *http.Cookie {
	return New(name, value, 400*24*time.Hour)
}

// Forget returns an expired cookie that instructs the browser to remove the
// cookie named name. Browsers delete a cookie only when the path and domain
// match the ones it was set with, so set Path and Domain on the returned
// cookie if the original cookie set them.
func Forget(name string) *http.Cookie {
	cookie := Session(name, "")
	cookie.MaxAge = -1

	return cookie
}

// Encrypt encrypts value for the cookie named name using encrypter. It
// prepends a prefix derived from name and the encryption key so that a value
// copied into another cookie fails decryption.
func Encrypt(encrypter *crypt.Encrypter, name, value string) string {
	return encrypter.EncryptString(prefix(name, encrypter.Keys()[0]) + value)
}

// Decrypt decrypts a cookie value produced by [Encrypt] for the cookie named
// name. It returns false if the value was modified, encrypted for a different
// cookie name, or encrypted with a key encrypter does not hold.
func Decrypt(encrypter *crypt.Encrypter, name, value string) (string, bool) {
	decrypted, err := encrypter.DecryptString(value)
	if err != nil {
		return "", false
	}

	for _, key := range encrypter.Keys() {
		if plain, ok := strings.CutPrefix(decrypted, prefix(name, key)); ok {
			return plain, true
		}
	}

	return "", false
}

// prefix is Laravel's cookie value prefix: an HMAC-SHA1 of the name, in
// hex, and a pipe.
func prefix(name string, key []byte) string {
	mac := hmac.New(sha1.New, key)
	mac.Write([]byte(name + "v2"))

	return hex.EncodeToString(mac.Sum(nil)) + "|"
}

// Escape percent-encodes a cookie value for the Set-Cookie header so it can
// hold arbitrary text. The HTTP kernel escapes each outgoing cookie
// automatically.
func Escape(value string) string {
	// The value is escaped as url.QueryEscape escapes it, but with %20 for
	// a space, in one allocation.
	escaped := 0
	for i := range len(value) {
		if !unreserved(value[i]) {
			escaped++
		}
	}
	if escaped == 0 {
		return value
	}

	var b strings.Builder
	b.Grow(len(value) + 2*escaped)
	for i := range len(value) {
		if c := value[i]; unreserved(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&15])
		}
	}

	return b.String()
}

const upperHex = "0123456789ABCDEF"

// unreserved reports whether c stands for itself in an escaped value.
func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~'
}

// Unescape reverses [Escape]. It returns values that are not percent-encoded
// unchanged.
func Unescape(value string) string {
	unescaped, err := url.PathUnescape(value)
	if err != nil {
		return value
	}

	return unescaped
}
