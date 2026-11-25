package middleware

import (
	"context"
	"net/http"
	"slices"

	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/web"
)

// EncryptCookies encrypts the cookies a response sets and decrypts the
// cookies a request sends, so a visitor can neither read nor change them.
// A cookie that doesn't decrypt is dropped, as though it was never sent.
type EncryptCookies struct {
	// Except names the cookies that are sent and read as plain text, such
	// as one that JavaScript or another application reads.
	Except []string
}

type encryptedCookiesKey struct{}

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
