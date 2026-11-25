package urls

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.laravel.com/crypt"
)

// Laravel Classic signed this URL with this key, so both frameworks accept
// each other's links.
func TestSignedURLsMatchLaravelClassic(t *testing.T) {
	const signed = "http://localhost/invoices/1?expires=2000000000&signature=f3721b4dfac03380e99b29a5e9cf416e4d307bfcec9972cfbc5d55bb419cdb7f"

	g := generator()
	g.Now = func() time.Time { return time.Unix(2_000_000_000-3600, 0) }

	got, err := g.TemporarySignedRoute("invoices", time.Hour, Params{"invoice": 1})
	if err != nil || got != signed {
		t.Fatalf("TemporarySignedRoute = %q, %v, want %q", got, err, signed)
	}

	_, query, _ := strings.Cut(signed, "?")
	if err := g.Verify(at("/invoices/1", query)); err != nil {
		t.Errorf("Verify = %v", err)
	}

	// A link that expires at a time, rather than after a span, signs the
	// same way, whatever the time is now.
	g.Now = func() time.Time { return time.Unix(1_000_000_000, 0) }
	expires := time.Unix(2_000_000_000, 0)
	if got, err := g.TemporarySignedRouteUntil("invoices", expires, Params{"invoice": 1}); err != nil || got != signed {
		t.Errorf("TemporarySignedRouteUntil = %q, %v, want %q", got, err, signed)
	}
	if got, err := g.TemporarySignedURLUntil("/invoices/1", expires, nil); err != nil || got != signed {
		t.Errorf("TemporarySignedURLUntil = %q, %v, want %q", got, err, signed)
	}
}

func TestVerify(t *testing.T) {
	g := generator()
	signed, _ := g.TemporarySignedRoute("invoices", time.Hour, Params{"invoice": 1, "plan": "pro"})
	_, query, _ := strings.Cut(signed, "?")

	tests := []struct {
		name  string
		path  string
		query string
		want  error
	}{
		{"intact", "/invoices/1", query, nil},
		{"trailing slash", "/invoices/1/", query, nil},
		{"another path", "/invoices/2", query, ErrInvalidSignature},
		{"changed value", "/invoices/1", strings.Replace(query, "plan=pro", "plan=max", 1), ErrInvalidSignature},
		{"added parameter", "/invoices/1", "admin=1&" + query, ErrInvalidSignature},
		{"no signature", "/invoices/1", "plan=pro", ErrInvalidSignature},
		{"two signatures", "/invoices/1", query + "&signature=00", ErrInvalidSignature},
		{"two expiries", "/invoices/1", "expires=9999999999&" + query, ErrInvalidSignature},
	}

	for _, test := range tests {
		if err := g.Verify(at(test.path, test.query)); !errors.Is(err, test.want) {
			t.Errorf("%s: Verify = %v, want %v", test.name, err, test.want)
		}
	}

	g.Now = func() time.Time { return time.Unix(1_900_000_000, 0).Add(time.Hour + time.Second) }
	if err := g.Verify(at("/invoices/1", query)); !errors.Is(err, ErrExpired) {
		t.Errorf("past the expiry: Verify = %v, want ErrExpired", err)
	}
}

func TestVerifyIgnoresListedParametersButNeverTheExpiry(t *testing.T) {
	g := generator()
	g.Ignore = []string{"utm_source", "expires"}
	signed, _ := g.TemporarySignedRoute("invoices", time.Hour, Params{"invoice": 1})
	_, query, _ := strings.Cut(signed, "?")

	if err := g.Verify(at("/invoices/1", query+"&utm_source=mail")); err != nil {
		t.Errorf("an ignored parameter: Verify = %v", err)
	}

	if err := g.Verify(at("/invoices/1", query+"&ref=home")); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("an unlisted parameter: Verify = %v, want ErrInvalidSignature", err)
	}
	if err := g.Verify(at("/invoices/1", query+"&ref=home&utm_source=mail"), "ref"); err != nil {
		t.Errorf("a parameter ignored for this call: Verify = %v", err)
	}

	later := strings.Replace(query, "expires=1900003600", "expires=9999999999", 1)
	if err := g.Verify(at("/invoices/1", later)); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("a changed expiry: Verify = %v, want ErrInvalidSignature", err)
	}
}

func TestSignedURLsReserveTheirOwnParameters(t *testing.T) {
	g := generator()

	if _, err := g.SignedRoute("invoices", Params{"invoice": 1, "expires": "2026-12-01"}); err == nil || !strings.Contains(err.Error(), `"expires" is reserved`) {
		t.Errorf("SignedRoute with an expires parameter: err = %v", err)
	}
	if _, err := g.TemporarySignedRoute("invoices", time.Hour, Params{"invoice": 1, "expires": 0}); err == nil || !strings.Contains(err.Error(), `"expires" is reserved`) {
		t.Errorf("TemporarySignedRoute with an expires parameter: err = %v", err)
	}
	if _, err := g.SignedRoute("invoices", Params{"invoice": 1, "signature": "abc"}); err == nil || !strings.Contains(err.Error(), `"signature" is reserved`) {
		t.Errorf("SignedRoute with a signature parameter: err = %v", err)
	}
}

func TestSigningNeedsAKey(t *testing.T) {
	g := generator()
	g.Key = ""

	if _, err := g.SignedRoute("invoices", Params{"invoice": 1}); !errors.Is(err, crypt.ErrMissingKey) {
		t.Errorf("SignedRoute without a key: err = %v, want crypt.ErrMissingKey", err)
	}
}

func TestPreviousKeysVerifyButNeverSign(t *testing.T) {
	old := generator()
	signed, _ := old.SignedRoute("invoices", Params{"invoice": 1})
	_, query, _ := strings.Cut(signed, "?")

	rotated := generator()
	rotated.Key, rotated.PreviousKeys = "base64:bmV3", []string{old.Key}

	if err := rotated.Verify(at("/invoices/1", query)); err != nil {
		t.Errorf("a URL signed by the previous key: Verify = %v", err)
	}
	if resigned, _ := rotated.SignedRoute("invoices", Params{"invoice": 1}); resigned == signed {
		t.Error("the rotated generator signed with the previous key")
	}
}

func TestSignedRoutesVerifyOnTheirOwnHost(t *testing.T) {
	g := generator().WithRoot("https://localhost:8443")

	for _, test := range []struct {
		name   string
		params Params
		root   string
		path   string
	}{
		{"home", nil, "https://localhost:8443", "/"},
		{"tenant.home", Params{"account": "Acme"}, "https://ACME.example.com:8443", "/dashboard/"},
	} {
		link, err := g.SignedRoute(test.name, test.params)
		if err != nil {
			t.Fatal(err)
		}

		_, query, _ := strings.Cut(link, "?")
		if err := g.WithRoot(test.root).Verify(at(test.path, query)); err != nil {
			t.Errorf("Verify(%q) from %s = %v, want nil", link, test.root, err)
		}
	}
}

// at returns the URL a request for path and query arrives with.
func at(path, query string) *url.URL {
	return &url.URL{Path: path, RawQuery: query}
}
