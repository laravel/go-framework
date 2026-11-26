package middleware

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"go.laravel.com/web"
)

// peeked is how much of a body SpoofMethods reads to find the _method
// field.
const peeked = 64 << 10

// SpoofMethods lets HTML forms, which only submit GET and POST requests,
// target PUT, PATCH, and DELETE routes. For a POST request, SpoofMethods
// rewrites r.Method from the X-HTTP-Method-Override header, the _method form
// field, or the _method query parameter, in that order of precedence.
//
// Because SpoofMethods runs as global middleware before routing, it inspects
// only the first 64 KiB of the request body and replays those bytes so the
// body remains unread for downstream handlers. Place the _method input before
// any file inputs in multipart forms.
type SpoofMethods struct{}

// Handle rewrites r.Method to PUT, PATCH, or DELETE on POST requests that
// supply a method override, then calls next.
func (SpoofMethods) Handle(r *web.Request, next web.Next) *web.Response {
	if r.Method != http.MethodPost {
		return next(r)
	}

	method := r.Header.Get("X-HTTP-Method-Override")
	if method == "" {
		method = methodField(r)
	}
	if method == "" {
		method = r.URL.Query().Get("_method")
	}

	switch method = strings.ToUpper(method); method {
	case http.MethodPut, http.MethodPatch, http.MethodDelete:
		r.Method = method
	}

	return next(r)
}

// methodField returns the _method field of a form body, or "". The body
// stays readable from its start.
func methodField(r *web.Request) string {
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	isForm := mediaType == "application/x-www-form-urlencoded"
	if !isForm && mediaType != "multipart/form-data" || r.Body == nil {
		return ""
	}

	// A failed read fails again when the rest of the body is read, which
	// is where the error is reported.
	start, _ := io.ReadAll(io.LimitReader(r.Body, peeked))
	r.Body = replay{io.MultiReader(bytes.NewReader(start), r.Body), r.Body}

	if isForm {
		// A pair cut off by the limit is dropped, since its value may be
		// incomplete.
		if len(start) == peeked {
			start = start[:max(bytes.LastIndexByte(start, '&'), 0)]
		}
		fields, _ := url.ParseQuery(string(start))

		return fields.Get("_method")
	}

	parts := multipart.NewReader(bytes.NewReader(start), params["boundary"])
	for {
		part, err := parts.NextPart()
		if err != nil || part.FileName() != "" {
			return ""
		}

		value, err := io.ReadAll(part)
		if err != nil {
			return ""
		}
		if part.FormName() == "_method" {
			return string(value)
		}
	}
}

// replay reads a body again from its start and closes the original.
type replay struct {
	io.Reader
	io.Closer
}
