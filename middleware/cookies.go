package middleware

import (
	"context"
	"net/http"
	"slices"

	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/web"
)

// EncryptCookies encrypts outgoing response cookies with [cookie.Encrypt] and
// decrypts incoming request cookies with [cookie.Decrypt] so visitors cannot
// read or tamper with cookie values. Any incoming cookie that fails decryption
// is discarded before the handler runs.
type EncryptCookies struct {
	// Except lists cookie names to send and read as plain text, such as
	// cookies accessed by client-side JavaScript or another service.
	Except []string
}

type encryptedCookiesKey struct{}

// Handle decrypts incoming cookies before calling next and encrypts outgoing
// cookies on the returned response. It fails the request if the application's
// encrypter is unavailable or encryption fails.
func (m EncryptCookies) Handle(r *web.Request, next web.Next) *web.Response {
	encrypter, err := crypt.From(r)
	if err != nil {
		return web.Fail(err)
	}

	received := []*http.Cookie{}
	for _, c := range r.Cookies() {
		if m.encrypts(c.Name) && !r.SentPlainCookie(c.Name) {
			value, ok := cookie.Decrypt(encrypter, c.Name, c.Value)
			if !ok {
				continue
			}

			c.Value = value
		}

		received = append(received, c)
	}
	r.SetCookies(received)

	res := next(r.WithContext(context.WithValue(r.Context(), encryptedCookiesKey{}, m)))

	cookies := res.Cookies()
	for i, c := range cookies {
		if !m.encrypts(c.Name) {
			continue
		}

		encrypted := *c
		if encrypted.Value, err = cookie.Encrypt(encrypter, c.Name, c.Value); err != nil {
			return web.Fail(err)
		}
		cookies[i] = &encrypted
	}

	return res
}

func (m EncryptCookies) encrypts(name string) bool {
	return !slices.Contains(m.Except, name)
}

// encryptsCookie reports whether an EncryptCookies middleware around the
// current one encrypts the cookie called name.
func encryptsCookie(r *web.Request, name string) (encrypts, runs bool) {
	m, runs := r.Context().Value(encryptedCookiesKey{}).(EncryptCookies)

	return runs && m.encrypts(name), runs
}
