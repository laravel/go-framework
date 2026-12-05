package httpclient

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"go.laravel.com/internal/telemetry"
)

// resolve returns the URL a request goes to: rawURL against the base URL,
// with its placeholders filled and its query parameters added.
func (c *Client) resolve(rawURL string) (*url.URL, error) {
	joined := rawURL
	if c.baseURL != "" && !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		base, baseQuery, _ := strings.Cut(c.baseURL, "?")
		path, query, _ := strings.Cut(rawURL, "?")
		joined = strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
		if query := strings.Trim(baseQuery+"&"+query, "&"); query != "" {
			joined += "?" + query
		}
	}
	expanded, err := expand(joined, c.params)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(expanded)
	switch {
	case err != nil:
		return nil, fmt.Errorf("httpclient: the URL %s isn't valid: %w", redact(expanded), err)
	case u.Scheme == "" && c.baseURL == "":
		return nil, fmt.Errorf("httpclient: the URL %s isn't absolute, and the client has no base URL", redact(expanded))
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("httpclient: the URL %s must start with http:// or https://", redact(expanded))
	case u.Host == "":
		return nil, fmt.Errorf("httpclient: the URL %s has no host", redact(expanded))
	}
	if len(c.query) > 0 {
		u.RawQuery = strings.Trim(u.RawQuery+"&"+c.query.Encode(), "&")
	}

	return u, nil
}

// expand fills the URL's {name} placeholders. A value fills one path
// segment, so it can't change the path around it. {+name} inserts a value
// as it is, such as a whole base URL.
func expand(rawURL string, params map[string]string) (string, error) {
	if params == nil {
		return rawURL, nil
	}

	var expanded strings.Builder
	rest := rawURL
	for {
		start := strings.IndexByte(rest, '{')
		if start < 0 {
			break
		}
		length := strings.IndexByte(rest[start:], '}')
		if length < 0 {
			break
		}
		expanded.WriteString(rest[:start])

		placeholder := rest[start+1 : start+length]
		name, reserved := strings.CutPrefix(placeholder, "+")
		value, ok := params[name]
		if !ok {
			return "", fmt.Errorf("httpclient: the URL has a {%s} placeholder without a value: give it one with URLParameters", placeholder)
		}
		if reserved {
			expanded.WriteString(escape(value, isReserved))
		} else {
			// Parsing resolves . and .. segments, even encoded, and an empty one changes the path.
			if value == "" || value == "." || value == ".." {
				return "", fmt.Errorf("httpclient: the URL parameter %s can't be %q", name, value)
			}
			expanded.WriteString(escape(value, isUnreserved))
		}

		rest = rest[start+length+1:]
	}
	expanded.WriteString(rest)

	return expanded.String(), nil
}

// escape percent-encodes each byte of s that keep doesn't keep.
func escape(s string, keep func(byte) bool) string {
	const hex = "0123456789ABCDEF"

	var escaped strings.Builder
	for i := range len(s) {
		if b := s[i]; keep(b) {
			escaped.WriteByte(b)
		} else {
			escaped.Write([]byte{'%', hex[b>>4], hex[b&15]})
		}
	}

	return escaped.String()
}

// isUnreserved reports whether b may appear in a path segment as it is.
func isUnreserved(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || strings.IndexByte("-._~", b) >= 0
}

// isReserved reports whether b may appear in a URL as it is.
func isReserved(b byte) bool {
	return b > ' ' && b < 0x7f && strings.IndexByte(`"<>\^`+"`{|}", b) < 0
}

// redact returns the URL for messages and logs, without credentials, a
// query string, or a fragment, which may hold secrets.
func redact(rawURL string) string {
	if end := strings.IndexAny(rawURL, "?#"); end >= 0 {
		rawURL = rawURL[:end]
	}
	scheme, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return rawURL
	}
	authority, _, _ := strings.Cut(rest, "/")
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		return scheme + "://" + rest[at+1:]
	}

	return rawURL
}

// originURL returns u with only its scheme and host, omitting credentials,
// path, query string, and fragment when the URL itself is a secret.
func originURL(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// redactURL returns u for logs and connection errors, keeping only its scheme
// and host when ctx came from [telemetry.SecretURL].
func redactURL(ctx context.Context, u *url.URL) string {
	if telemetry.IsSecretURL(ctx) {
		return originURL(u)
	}

	return redact(u.String())
}
