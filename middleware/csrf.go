package middleware

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/web"
)

const (
	// csrfHeader is the header that carries the session's token.
	csrfHeader = "X-CSRF-TOKEN"
	// csrfCookie is the cookie that gives JavaScript the session's token.
	// HTTP clients such as Axios send its value back in csrfCookieHeader.
	csrfCookie = "XSRF-TOKEN"
	// csrfCookieHeader is the header that carries the value of csrfCookie.
	csrfCookieHeader = "X-XSRF-TOKEN"
)

type csrfTokenMismatch struct{}

func (csrfTokenMismatch) Error() string   { return "CSRF token mismatch." }
func (csrfTokenMismatch) StatusCode() int { return http.StatusForbidden }
func (csrfTokenMismatch) Header() http.Header {
	return http.Header{"X-Csrf-Error": {"token-mismatch"}}
}

// ErrCSRFTokenMismatch is the HTTP 403 error returned by [ValidateCSRFToken]
// when a state-changing request does not pass origin verification and its CSRF
// token is missing or does not match the session's token. Its response includes
// the X-CSRF-Error: token-mismatch header so frontend clients can tell it apart
// from other 403 responses. Match it with [errors.Is] in [web.Errors.Render] or
// [web.Errors.Respond] to handle expired forms without catching other 403
// responses, such as authorization denials.
var ErrCSRFTokenMismatch error = csrfTokenMismatch{}

// ValidateCSRFToken protects your application against cross-site request
// forgery by verifying that state-changing requests originate from your own
// pages. GET, HEAD, and OPTIONS requests always pass. Other requests pass when
// the browser sends a matching Sec-Fetch-Site header, or when the request
// carries the session's CSRF token in the _token form field, the X-CSRF-TOKEN
// header, or the X-XSRF-TOKEN header (populated from the XSRF-TOKEN cookie).
// Requests that fail token validation receive a 403 [ErrCSRFTokenMismatch]
// response with an X-CSRF-Error: token-mismatch header.
//
// Unless OriginOnly is set, ValidateCSRFToken must run inside [StartSession].
// For routes handled by a standard [http.Handler], ValidateCSRFToken does not
// parse the request body, so those requests must pass the token in a header or
// pass the origin check.
type ValidateCSRFToken struct {
	// Except lists path patterns excluded from CSRF checks, such as
	// "webhooks/*" for third-party webhooks verified by signature.
	Except []string
	// OriginOnly checks the request's origin without reading the session or
	// setting the XSRF-TOKEN cookie. When the browser omits Sec-Fetch-Site,
	// a single Origin header must match the request's scheme, host, and port.
	// Behind a reverse proxy, configure [web.Proxies] so Laravel sees the
	// original scheme, host, and port.
	OriginOnly bool
	// AllowSameSite permits requests whose Sec-Fetch-Site header is
	// "same-site" (such as sibling subdomains) in addition to "same-origin".
	AllowSameSite bool
}

// Handle verifies the request's origin or CSRF token before calling next.
// It refreshes the XSRF-TOKEN cookie unless OriginOnly is set or the request
// is precognitive. Without OriginOnly, a missing session returns a 500 error.
func (m ValidateCSRFToken) Handle(r *web.Request, next web.Next) *web.Response {
	if !m.OriginOnly && !r.HasSession() {
		return web.Fail(errors.New("middleware: ValidateCSRFToken needs a session: it must run inside the StartSession middleware"))
	}

	if err := m.check(r); err != nil {
		return web.Fail(err)
	}

	res := next(r)
	if m.OriginOnly || r.IsPrecognitive() {
		return res
	}

	// The token read here is the one after the handler ran, which may have
	// signed the visitor in and replaced it.
	return res.WithCookie(lastingAsSession(config.From(r).Session, csrfCookie, r.Session().Token()))
}

func (m ValidateCSRFToken) check(r *web.Request) error {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	if r.Is(m.Except...) || m.validOrigin(r) {
		return nil
	}
	if m.OriginOnly {
		return &web.Error{Status: http.StatusForbidden, Message: "Origin mismatch."}
	}

	sent, err := csrfToken(r)
	if err != nil {
		return err
	}
	if sent == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(r.Session().Token())) != 1 {
		return ErrCSRFTokenMismatch
	}

	return nil
}

func (m ValidateCSRFToken) validOrigin(r *web.Request) bool {
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) > 0 {
		return sites[0] == "same-origin" || m.AllowSameSite && sites[0] == "same-site"
	}

	origins := r.Header.Values("Origin")
	if !m.OriginOnly || len(origins) != 1 {
		return false
	}

	defaultPort := ":80"
	if r.IsSecure() {
		defaultPort = ":443"
	}

	return origins[0] == strings.TrimSuffix(strings.ToLower(r.Root()), defaultPort)
}

// csrfToken returns the token the request carries, or "".
func csrfToken(r *web.Request) (string, error) {
	if err := r.ParseInput(); err != nil {
		return "", err
	}
	var body struct {
		Token string `json:"_token"`
	}
	if err := r.BindInto(&body); err == nil && body.Token != "" {
		return body.Token, nil
	}
	if header := r.Header.Get(csrfHeader); header != "" {
		return header, nil
	}

	xsrf := r.Header.Get(csrfCookieHeader)
	if xsrf == "" {
		return "", nil
	}
	if encrypts, _ := encryptsCookie(r, csrfCookie); !encrypts {
		return xsrf, nil
	}

	encrypter, err := crypt.From(r)
	if err != nil {
		return "", err
	}

	// Decrypting as the cookie's value accepts only what was encrypted for
	// that cookie, not any value the application has encrypted.
	value, _ := cookie.Decrypt(encrypter, csrfCookie, xsrf)

	return value, nil
}
