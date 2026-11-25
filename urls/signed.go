package urls

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/crypt"
)

var (
	// ErrInvalidSignature means a URL's signature is missing or doesn't
	// match the URL.
	ErrInvalidSignature = errors.New("urls: invalid signature")
	// ErrExpired means a signed URL is intact but past its expiry.
	ErrExpired = errors.New("urls: signed URL has expired")
)

// SignedRoute returns the URL to a named route with a signature, with the
// route's parameters given as [Generator.Route] takes them:
//
//	link, err := g.SignedRoute("unsubscribe", "user", user.ID)
//
// The ValidateSignature middleware rejects the URL once anything in it
// changes. It fails as Route does, when a parameter is named signature or
// expires, which a signed URL keeps for itself, and with
// [crypt.ErrMissingKey] when there is no Key.
func (g *Generator) SignedRoute(name string, params ...any) (string, error) {
	return g.signedRoute(name, params, Params{})
}

// TemporarySignedRoute returns a signed URL that stops working after
// lifetime:
//
//	link, err := g.TemporarySignedRoute("invitations.accept", 7*24*time.Hour, "event", event.ID)
func (g *Generator) TemporarySignedRoute(name string, lifetime time.Duration, params ...any) (string, error) {
	return g.TemporarySignedRouteUntil(name, g.time().Add(lifetime), params...)
}

// TemporarySignedRouteUntil returns a signed URL that stops working at
// expires, such as when an invoice falls due:
//
//	link, err := g.TemporarySignedRouteUntil("invoices.pay", invoice.DueAt, "invoice", invoice.ID)
func (g *Generator) TemporarySignedRouteUntil(name string, expires time.Time, params ...any) (string, error) {
	return g.signedRoute(name, params, Params{"expires": expires.Unix()})
}

// TemporarySignedURL returns the URL to path, with query, signed so that it
// stops working after lifetime. Give path escaped, as a request sends it:
//
//	link, err := g.TemporarySignedURL("/downloads/report%201.pdf", time.Hour, nil)
//
// It fails when query has a signature or expires parameter, which a signed
// URL keeps for itself, and with [crypt.ErrMissingKey] when there is no Key.
func (g *Generator) TemporarySignedURL(path string, lifetime time.Duration, query url.Values) (string, error) {
	return g.TemporarySignedURLUntil(path, g.time().Add(lifetime), query)
}

// TemporarySignedURLUntil returns the URL to path, with query, signed so
// that it stops working at expires, as [Generator.TemporarySignedURL]
// does.
func (g *Generator) TemporarySignedURLUntil(path string, expires time.Time, query url.Values) (string, error) {
	if g.Key == "" {
		return "", crypt.ErrMissingKey
	}
	values := url.Values{}
	for name, value := range query {
		if err := reserved(name); err != nil {
			return "", fmt.Errorf("urls: %w", err)
		}
		values[name] = value
	}
	values.Set("expires", strconv.FormatInt(expires.Unix(), 10))

	return g.sign(join(g.Root, "/"+strings.TrimLeft(path, "/")) + "?" + values.Encode()), nil
}

// signedRoute signs the URL to a named route with params and the signed
// URL's own parameters.
func (g *Generator) signedRoute(name string, given []any, signed Params) (string, error) {
	if g.Key == "" {
		return "", crypt.ErrMissingKey
	}
	params, err := paramsOf(given)
	if err != nil {
		return "", fmt.Errorf("urls: route %q: %w", name, err)
	}
	for param := range params {
		if err := reserved(param); err != nil {
			return "", fmt.Errorf("urls: route %q: %w", name, err)
		}
	}
	maps.Copy(signed, params)

	link, err := g.route(name, signed)
	if err != nil {
		return "", err
	}

	return g.sign(link), nil
}

// reserved reports a parameter that a signed URL keeps for itself.
func reserved(name string) error {
	if name == "signature" || name == "expires" {
		return fmt.Errorf("%q is reserved in signed URLs, so rename the parameter", name)
	}

	return nil
}

// sign returns link with its signature added to its query string.
func (g *Generator) sign(link string) string {
	separator := "?"
	if strings.Contains(link, "?") {
		separator = "&"
	}

	return link + separator + "signature=" + hex.EncodeToString(mac(g.Key, link))
}

// Verify checks the signature of the URL a request arrived with, its path
// as sent and its raw query. It returns [ErrInvalidSignature] or [ErrExpired] when
// the URL can't be trusted, and [crypt.ErrMissingKey] when there is no Key.
// The query parameters named in ignore may have changed, as those in
// g.Ignore may.
func (g *Generator) Verify(link *url.URL, ignore ...string) error {
	if g.Key == "" {
		return crypt.ErrMissingKey
	}

	var signatures, expiries, kept []string
	for pair := range strings.SplitSeq(link.RawQuery, "&") {
		name, value, _ := strings.Cut(pair, "=")
		switch {
		case name == "signature":
			signatures = append(signatures, value)
		case name == "expires":
			expiries = append(expiries, value)
			kept = append(kept, pair)
		case pair == "" || slices.Contains(g.Ignore, name) || slices.Contains(ignore, name):
		default:
			kept = append(kept, pair)
		}
	}
	if len(signatures) != 1 || len(expiries) > 1 {
		return ErrInvalidSignature
	}

	signed := join(g.Root, link.EscapedPath())
	if len(kept) > 0 {
		signed += "?" + strings.Join(kept, "&")
	}

	given, err := hex.DecodeString(signatures[0])
	if err != nil {
		return ErrInvalidSignature
	}
	valid := false
	for _, key := range append([]string{g.Key}, g.PreviousKeys...) {
		// Every key is checked, so the time taken doesn't say which matched.
		if hmac.Equal(given, mac(key, signed)) {
			valid = true
		}
	}
	if !valid {
		return ErrInvalidSignature
	}

	if len(expiries) == 1 {
		at, err := strconv.ParseInt(expiries[0], 10, 64)
		if err != nil {
			return ErrInvalidSignature
		}
		if g.time().Unix() > at {
			return ErrExpired
		}
	}

	return nil
}

func (g *Generator) time() time.Time {
	if g.Now != nil {
		return g.Now()
	}

	return time.Now()
}

func mac(key, link string) []byte {
	hash := hmac.New(sha256.New, []byte(key))
	hash.Write([]byte(link))

	return hash.Sum(nil)
}
