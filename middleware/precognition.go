package middleware

import (
	"net/http"
	"strings"

	"go.laravel.com/web"
)

// HandlePrecognitiveRequests enables Laravel Precognition live validation on a
// route, matching Laravel's
// Illuminate\Foundation\Http\Middleware\HandlePrecognitiveRequests middleware.
//
// When an incoming request carries the Precognition: true header,
// HandlePrecognitiveRequests marks the request as precognitive via
// [web.Request.SetPrecognitive] and attaches Precognition: true to the
// response. Every response passing through this middleware also receives
// Vary: Precognition so caches distinguish precognitive responses from normal
// ones.
//
// Warning: apply HandlePrecognitiveRequests only to routes whose handler
// validates input before performing side effects. A handler that never calls
// Request.Validate (or performs side effects before validating) runs to
// completion even on precognitive requests.
type HandlePrecognitiveRequests struct{}

// Handle marks precognitive requests and adds the Precognition and Vary
// response headers.
func (HandlePrecognitiveRequests) Handle(r *web.Request, next web.Next) *web.Response {
	attempting := r.IsAttemptingPrecognition()
	if attempting {
		r.SetPrecognitive(true)
	}

	res := next(r)
	if attempting {
		res.Header.Set("Precognition", "true")
	}
	addVary(res.Header, "Precognition")

	return res
}

// addVary appends token to header's Vary values unless it is already present
// (case-insensitively), preserving existing Vary entries.
func addVary(header http.Header, token string) {
	for _, value := range header.Values("Vary") {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return
			}
		}
	}

	header.Add("Vary", token)
}
