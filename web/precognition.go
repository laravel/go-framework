package web

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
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
	pattern := regexp.QuoteMeta(strings.Join(values, ","))
	pattern = strings.ReplaceAll(pattern, `\*`, `[^.]+`)
	pattern = strings.ReplaceAll(pattern, ",", "|")
	fields, err := regexp.Compile(`^(?:` + pattern + `)$`)
	if err != nil {
		return nil, Errorf(http.StatusBadRequest, "Invalid Precognition-Validate-Only header.")
	}

	return fields.MatchString, nil
}
