package web

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// HandlePrecognitiveRequests enables live validation before the route's other
// middleware run. Register it with the route's Precognitive method.
type HandlePrecognitiveRequests struct{}

// Handle marks validation requests and distinguishes them in cached responses.
func (HandlePrecognitiveRequests) Handle(r *Request, next Next) *Response {
	r.state.precognitive = r.IsAttemptingPrecognition()
	res := next(r)
	res.Header.Add("Vary", "Precognition")
	if r.IsPrecognitive() {
		res.Header.Set("Precognition", "true")
	}

	return res
}

// IsAttemptingPrecognition reports whether the client requested live validation,
// even before routing or on a route that doesn't support it.
func (r *Request) IsAttemptingPrecognition() bool {
	return r.Header.Get("Precognition") == "true"
}

// IsPrecognitive reports whether the route is handling a live validation request.
func (r *Request) IsPrecognitive() bool {
	return r.state.precognitive
}

// A successful check must return through the handler's ordinary error branch:
// the form may contain fields that haven't been validated or couldn't bind.
var errPrecognitionPassed = errors.New("precognitive validation passed")

// A successful check must not hide a failure joined to it with errors.Join.
func precognitionPassed(err error) bool {
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		return precognitionPassed(err.Unwrap())
	case interface{ Unwrap() []error }:
		errs := err.Unwrap()
		return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !precognitionPassed(err) })
	}

	return err == errPrecognitionPassed
}

func (r *Request) validationFilter() (func(string) bool, error) {
	values := r.Header.Values("Precognition-Validate-Only")
	if len(values) == 0 {
		return nil, nil
	}

	var exact map[string]struct{}
	var wildcards []string
	var seenWildcard map[string]struct{}

	for _, header := range values {
		for item := range strings.SplitSeq(header, ",") {
			if strings.ContainsRune(item, '*') {
				if seenWildcard == nil {
					seenWildcard = map[string]struct{}{}
				}
				if _, exists := seenWildcard[item]; !exists {
					seenWildcard[item] = struct{}{}
					wildcards = append(wildcards, item)
				}
				continue
			}
			if exact == nil {
				exact = map[string]struct{}{}
			}
			exact[item] = struct{}{}
		}
	}

	return func(path string) bool {
		if _, ok := exact[path]; ok {
			return true
		}
		for _, pattern := range wildcards {
			if matchFieldPattern(pattern, path) {
				return true
			}
		}

		return false
	}, nil
}

// matchFieldPattern reports whether path matches a Precognition-Validate-Only
// entry, where each '*' stands for one or more non-dot runes (matching [^.]+).
func matchFieldPattern(pattern, path string) bool {
	for {
		patSeg, patRest, patMore := strings.Cut(pattern, ".")
		pathSeg, pathRest, pathMore := strings.Cut(path, ".")
		if patMore != pathMore || !matchFieldSegment(patSeg, pathSeg) {
			return false
		}
		if !patMore {
			return true
		}
		pattern, path = patRest, pathRest
	}
}

func matchFieldSegment(pattern, value string) bool {
	star := strings.IndexByte(pattern, '*')
	if star < 0 {
		return pattern == value
	}
	if pattern == "*" {
		return len(value) > 0
	}
	prefix := pattern[:star]
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	value = value[len(prefix):]
	pattern = pattern[star:]

	for len(pattern) > 0 {
		stars := 0
		for len(pattern) > 0 && pattern[0] == '*' {
			stars++
			pattern = pattern[1:]
		}
		for range stars {
			if len(value) == 0 {
				return false
			}
			_, size := utf8.DecodeRuneInString(value)
			value = value[size:]
		}
		if len(pattern) == 0 {
			return true
		}
		next := strings.IndexByte(pattern, '*')
		if next < 0 {
			return strings.HasSuffix(value, pattern)
		}
		lit := pattern[:next]
		idx := strings.Index(value, lit)
		if idx < 0 {
			return false
		}
		value = value[idx+len(lit):]
		pattern = pattern[next:]
	}

	return len(value) == 0
}
