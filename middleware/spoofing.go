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

// SpoofMethods lets an HTML form, which can only send GET and POST, reach
// PUT, PATCH, and DELETE routes. A POST request is routed as the method in
// its X-HTTP-Method-Override header, or else in its form's _method field,
// or else in the _method parameter of its query string.
//
// It runs before routing, when the route's limits aren't known yet, so it
// looks for the field in the first 64 KiB of the body and leaves the body
// unread. Put the field before a form's file inputs.
type SpoofMethods struct{}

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
