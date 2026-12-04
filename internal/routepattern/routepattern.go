// Package routepattern parses the parameters in route paths and domains, so
// the router that matches them and the URL generator that fills them read
// one grammar.
package routepattern

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Kind is what a path segment or domain label stands for.
type Kind int

const (
	// Literal is text the URL carries as written.
	Literal Kind = iota
	// Parameter is {name}.
	Parameter
	// Optional is {name?}.
	Optional
	// Wildcard is {name...}, the rest of the path.
	Wildcard
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// IsName reports whether s can name a parameter: ASCII letters, digits, and
// underscores, not starting with a digit.
func IsName(s string) bool {
	return identifier.MatchString(s)
}

// Parse parses one segment of a route's path or one label of its domain: the
// parameter's name, the field after its colon, as slug in {post:slug}, and its
// kind. A part that doesn't parse is a [Literal] with an error saying why.
func Parse(part string) (name, field string, kind Kind, err error) {
	if part == "" {
		return "", "", Literal, errors.New("a path can't have an empty segment")
	}
	if !strings.ContainsAny(part, "{}") {
		return "", "", Literal, nil
	}
	if !strings.HasPrefix(part, "{") || !strings.HasSuffix(part, "}") {
		return "", "", Literal, fmt.Errorf("%q mixes text and a parameter: a parameter fills a whole segment, as in /users/{user}", part)
	}

	name, kind = part[1:len(part)-1], Parameter
	if trimmed, ok := strings.CutSuffix(name, "?"); ok {
		name, kind = trimmed, Optional
	} else if trimmed, ok := strings.CutSuffix(name, "..."); ok {
		name, kind = trimmed, Wildcard
	}
	name, field, hasField := strings.Cut(name, ":")
	if !IsName(name) || hasField && (kind == Wildcard || !IsName(field)) {
		return "", "", Literal, fmt.Errorf("%q isn't a parameter: write {name}, {name?}, {name...}, or {name:field}, where name and field have letters, digits, and underscores", part)
	}

	return name, field, kind, nil
}

// IsHostLabel reports whether label is one non-empty label of a host name.
func IsHostLabel(label string) bool {
	return label != "" && strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
}

// EscapeSegment escapes one path segment for a URL. A "." or ".." segment is
// written as %2E or %2E%2E, since browsers resolve dot segments away (RFC 3986
// section 5.2.4) and the URL would point somewhere else.
func EscapeSegment(segment string) string {
	if segment == "." || segment == ".." {
		return strings.Repeat("%2E", len(segment))
	}
	return url.PathEscape(segment)
}
