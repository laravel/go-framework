// Package cookie builds the cookies an application sends.
//
// A cookie is a standard [http.Cookie], attached to a response with its
// WithCookie method:
//
//	return web.Text("Saved").WithCookie(cookie.Lasting("theme", "dark", 30*24*time.Hour))
//
// The constructors here return cookies that JavaScript can't read. When a
// response is sent, each of its cookies takes the session cookie's Path,
// Domain, Secure, and SameSite attributes unless it sets its own, so you
// usually choose only the name, the value, and the lifetime.
//
// The EncryptCookies middleware, which the web middleware group includes,
// encrypts cookie values with [Encrypt].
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

// New returns a cookie that lasts until the visitor closes their browser.
func New(name, value string) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, HttpOnly: true}
}

// Lasting returns a cookie that the browser keeps for lifetime.
func Lasting(name, value string, lifetime time.Duration) *http.Cookie {
	cookie := New(name, value)
	cookie.MaxAge = max(int(lifetime/time.Second), 1)

	return cookie
}

// Forever returns a cookie that the browser keeps for 400 days, the longest
// that browsers allow.
func Forever(name, value string) *http.Cookie {
	return Lasting(name, value, 400*24*time.Hour)
}

// Forget returns a cookie that removes the cookie called name from the
// browser. The browser removes a cookie only when the path and the domain
// match the ones it was set with, so set Path and Domain on the result when
// the cookie had its own.
func Forget(name string) *http.Cookie {
	cookie := New(name, "")
	cookie.MaxAge = -1

	return cookie
}

// Encrypt encrypts a cookie's value. The plaintext begins with a prefix
// derived from the cookie's name and the key, so a value copied into
// another cookie doesn't decrypt there.
func Encrypt(encrypter *crypt.Encrypter, name, value string) (string, error) {
	return encrypter.EncryptString(prefix(name, encrypter.Keys()[0]) + value)
}

// Decrypt returns the value [Encrypt] encrypted for the cookie called name.
// It reports false when the value was changed, was encrypted for another
// cookie, or wasn't encrypted with one of the application's keys.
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

// Escape percent-encodes a cookie's value for the Set-Cookie header, so it
// can hold any text. The kernel escapes each cookie it sends.
func Escape(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

// Unescape reverses [Escape]. A value that isn't percent-encoded is
// returned as it is.
func Unescape(value string) string {
	unescaped, err := url.PathUnescape(value)
	if err != nil {
		return value
	}

	return unescaped
}
