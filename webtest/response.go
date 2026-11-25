package webtest

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/cookie"
	"go.laravel.com/crypt"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// A Response is what the handler sent back.
type Response struct {
	// Status is the status code.
	Status int
	// Header holds the response's headers.
	Header http.Header
	// Body is the response's whole body.
	Body string
	// Request is the request as the application saw it, with its route and
	// session. It is nil when the handler isn't an application.
	Request *web.Request
	// Cause is the error the response was rendered from, such as the error
	// a handler passed to web.Fail, or nil.
	Cause error
	// Reported holds the errors the request reported, in order: the server
	// errors it failed with, and those it passed to Request.Report.
	Reported []error
	// Redirects are the redirects the client followed to reach this
	// response, in order, starting with the response to the request the
	// test sent.
	Redirects []*Response

	// url is the URL of the request the client sent, and referer the page
	// it said it came from.
	url     *url.URL
	referer string
	cookies []*http.Cookie
	client  *Client
	t       testing.TB
}

// sent returns the response to the request the test sent: the first
// redirect the client followed, or this response.
func (res *Response) sent() *Response {
	if len(res.Redirects) > 0 {
		return res.Redirects[0]
	}

	return res
}

// chain returns the redirects the client followed and this response, in
// order.
func (res *Response) chain() []*Response {
	return append(slices.Clip(res.Redirects), res)
}

// followWith returns the method a browser follows the response to request
// with, and false when it doesn't follow it: when the response isn't a
// redirect to a path on the request's host, or is a 307 or 308 that would
// send the request's body again.
func (res *Response) followWith(request *http.Request) (string, bool) {
	location, err := url.Parse(res.Header.Get("Location"))
	if err != nil || location.String() == "" || location.Host != "" && location.Host != request.Host {
		return "", false
	}
	bodiless := request.Method == http.MethodGet || request.Method == http.MethodHead
	switch res.Status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		if request.Method == http.MethodHead {
			return http.MethodHead, true
		}
		return http.MethodGet, true
	case http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return request.Method, bodiless
	}

	return "", false
}

// Cookie returns the cookie that the response, or a redirect the client
// followed to reach it, last set under name, or nil. Its value is the one
// the application gave it: decrypted when the route encrypts cookies.
func (res *Response) Cookie(name string) *http.Cookie {
	chain := res.chain()
	for i := len(chain) - 1; i >= 0; i-- {
		if set := chain[i].cookie(name); set != nil {
			return set
		}
	}

	return nil
}

func (res *Response) cookie(name string) *http.Cookie {
	for _, set := range res.cookies {
		if set.Name != name {
			continue
		}

		plain := *set
		plain.Value = cookie.Unescape(set.Value)
		if res.Request != nil {
			if encrypter, err := crypt.From(res.Request); err == nil {
				if value, ok := cookie.Decrypt(encrypter, name, plain.Value); ok {
					plain.Value = value
				}
			}
		}

		return &plain
	}

	return nil
}

// JSON decodes the body into dst, and fails the test when it can't.
func (res *Response) JSON(dst any) {
	res.t.Helper()

	if err := json.Unmarshal([]byte(res.Body), dst); err != nil {
		res.fail("the body doesn't decode into %T: %v", dst, err)
		res.t.FailNow()
	}
}

// AssertStatus checks the status code of the response, which is the page
// that any redirects led to. To check a redirect, use
// [Response.AssertRedirect] or [Client.WithoutRedirects].
func (res *Response) AssertStatus(status int) *Response {
	res.t.Helper()

	switch {
	case res.Status == status:
	case status >= 300 && status < 400 && len(res.Redirects) > 0:
		res.fail("want status %d %s, but the client followed the redirect: check it with AssertRedirect, or send the request with client.WithoutRedirects()", status, http.StatusText(status))
	default:
		res.fail("want status %d %s", status, http.StatusText(status))
	}

	return res
}

// AssertOK checks for a 200.
func (res *Response) AssertOK() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusOK)
}

// AssertCreated checks for a 201.
func (res *Response) AssertCreated() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusCreated)
}

// AssertNoContent checks for a 204 with an empty body.
func (res *Response) AssertNoContent() *Response {
	res.t.Helper()

	if res.Status != http.StatusNoContent || res.Body != "" {
		res.fail("want status 204 No Content with an empty body")
	}

	return res
}

// AssertUnauthorized checks for a 401.
func (res *Response) AssertUnauthorized() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusUnauthorized)
}

// AssertForbidden checks for a 403.
func (res *Response) AssertForbidden() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusForbidden)
}

// AssertNotFound checks for a 404.
func (res *Response) AssertNotFound() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusNotFound)
}

// AssertAccepted checks for a 202.
func (res *Response) AssertAccepted() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusAccepted)
}

// AssertMovedPermanently checks for a 301.
func (res *Response) AssertMovedPermanently() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusMovedPermanently)
}

// AssertFound checks for a 302, the status of web.Redirect.
func (res *Response) AssertFound() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusFound)
}

// AssertNotModified checks for a 304.
func (res *Response) AssertNotModified() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusNotModified)
}

// AssertTemporaryRedirect checks for a 307.
func (res *Response) AssertTemporaryRedirect() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusTemporaryRedirect)
}

// AssertPermanentRedirect checks for a 308.
func (res *Response) AssertPermanentRedirect() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusPermanentRedirect)
}

// AssertBadRequest checks for a 400.
func (res *Response) AssertBadRequest() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusBadRequest)
}

// AssertPaymentRequired checks for a 402.
func (res *Response) AssertPaymentRequired() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusPaymentRequired)
}

// AssertMethodNotAllowed checks for a 405.
func (res *Response) AssertMethodNotAllowed() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusMethodNotAllowed)
}

// AssertNotAcceptable checks for a 406.
func (res *Response) AssertNotAcceptable() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusNotAcceptable)
}

// AssertRequestTimeout checks for a 408.
func (res *Response) AssertRequestTimeout() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusRequestTimeout)
}

// AssertConflict checks for a 409.
func (res *Response) AssertConflict() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusConflict)
}

// AssertGone checks for a 410.
func (res *Response) AssertGone() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusGone)
}

// AssertUnsupportedMediaType checks for a 415.
func (res *Response) AssertUnsupportedMediaType() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusUnsupportedMediaType)
}

// AssertUnprocessable checks for a 422.
func (res *Response) AssertUnprocessable() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusUnprocessableEntity)
}

// AssertFailedDependency checks for a 424.
func (res *Response) AssertFailedDependency() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusFailedDependency)
}

// AssertTooManyRequests checks for a 429.
func (res *Response) AssertTooManyRequests() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusTooManyRequests)
}

// AssertInternalServerError checks for a 500.
func (res *Response) AssertInternalServerError() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusInternalServerError)
}

// AssertServiceUnavailable checks for a 503.
func (res *Response) AssertServiceUnavailable() *Response {
	res.t.Helper()

	return res.AssertStatus(http.StatusServiceUnavailable)
}

// AssertSuccessful checks for a successful status: any 2xx.
func (res *Response) AssertSuccessful() *Response {
	res.t.Helper()

	return res.assertStatusClass(2, "a successful status, 2xx")
}

// AssertClientError checks for a client error: any 4xx.
func (res *Response) AssertClientError() *Response {
	res.t.Helper()

	return res.assertStatusClass(4, "a client error, 4xx")
}

// AssertServerError checks for a server error: any 5xx. For a 500 only,
// use [Response.AssertInternalServerError].
func (res *Response) AssertServerError() *Response {
	res.t.Helper()

	return res.assertStatusClass(5, "a server error, 5xx")
}

func (res *Response) assertStatusClass(class int, want string) *Response {
	res.t.Helper()

	if res.Status/100 != class {
		res.fail("want %s", want)
	}

	return res
}

// AssertRedirect checks that the request the test sent redirected to
// location: a path such as /dashboard, or a whole URL. A path matches a
// redirect to that path on any host. The response is the page the redirect
// led to, so later assertions check that page.
func (res *Response) AssertRedirect(location string) *Response {
	res.t.Helper()

	if location == "" {
		res.fail("AssertRedirect needs the location to expect: for a location you can't predict, such as one with a generated ID, use AssertRedirectContains with the part you can, or AssertRedirectToRoute")
		return res
	}
	sent := res.sent()
	got := sent.Header.Get("Location")
	if !sent.isRedirect() || (got != location && pathOf(got) != location) {
		res.fail("want a redirect to %s", location)
	}

	return res
}

// AssertRedirectContains checks that the request the test sent redirected
// to a location that contains text, such as a query parameter.
func (res *Response) AssertRedirectContains(text string) *Response {
	res.t.Helper()

	if sent := res.sent(); !sent.isRedirect() || !strings.Contains(sent.Header.Get("Location"), text) {
		res.fail("want a redirect to a location that contains %q", text)
	}

	return res
}

// AssertRedirectToRoute checks that the request the test sent redirected to
// the URL of the named route, filled in with params as urls.Route fills
// them:
//
//	client.Post("/posts", form).AssertRedirectToRoute("posts.show", "post", 1)
func (res *Response) AssertRedirectToRoute(name string, params ...any) *Response {
	res.t.Helper()

	want, ok := res.routeURL(name, params)
	if ok && !res.redirectsTo(want) {
		res.fail("want a redirect to %s, the route %q", want, name)
	}

	return res
}

// AssertRedirectToSignedRoute checks that the request the test sent
// redirected to a signed URL of the named route, filled in with params, as
// urls.SignedRoute and urls.TemporarySignedRoute make them. The signature
// must be valid, and a temporary URL must not have expired.
func (res *Response) AssertRedirectToSignedRoute(name string, params ...any) *Response {
	res.t.Helper()

	want, ok := res.routeURL(name, params)
	if !ok {
		return res
	}
	sent := res.sent()
	location, err := url.Parse(res.resolve(sent.Header.Get("Location")))
	if !sent.isRedirect() || err != nil {
		res.fail("want a redirect to a signed URL of the route %q", name)
		return res
	}
	if err := urls.Verify(sent.Request, location); err != nil {
		res.fail("want a redirect to a signed URL of the route %q, but its signature fails: %v", name, err)
		return res
	}

	var kept []string
	for pair := range strings.SplitSeq(location.RawQuery, "&") {
		if key, _, _ := strings.Cut(pair, "="); pair != "" && key != "expires" && key != "signature" {
			kept = append(kept, pair)
		}
	}
	location.RawQuery = strings.Join(kept, "&")
	if location.String() != res.resolve(want) {
		res.fail("want a redirect to a signed URL of %s, the route %q", want, name)
	}

	return res
}

// routeURL returns the URL of the named route, as the request the test sent
// would build it.
func (res *Response) routeURL(name string, params []any) (string, bool) {
	res.t.Helper()

	sent := res.sent()
	if sent.Request == nil {
		res.fail("the handler isn't an application, so it has no route %q", name)
		return "", false
	}
	link, err := urls.Route(sent.Request, name, params...)
	if err != nil {
		res.fail("the URL of the route %q can't be built: %v", name, err)
		return "", false
	}

	return link, true
}

// AssertRedirectBack checks that the request the test sent redirected back
// to the page it came from, as web.Back does. Send the request
// [Client.From] that page, so the test knows it:
//
//	client.From("/profile/edit").Post("/profile", form).AssertRedirectBack()
func (res *Response) AssertRedirectBack() *Response {
	res.t.Helper()

	switch from := res.sent().referer; {
	case from == "":
		res.fail(`the request didn't say which page it came from: send it from the page, as in client.From("/profile/edit").Post("/profile", form)`)
	case !res.redirectsTo(from):
		res.fail("want a redirect back to %s", from)
	}

	return res
}

// AssertRedirectBackWithErrors checks that the request the test sent
// redirected back, as [Response.AssertRedirectBack] does, with a validation
// error for each of the fields, as [Response.AssertInvalid] checks them.
func (res *Response) AssertRedirectBackWithErrors(fields ...string) *Response {
	res.t.Helper()

	return res.AssertRedirectBack().AssertInvalid(fields...)
}

// AssertRedirectBackWithoutErrors checks that the request the test sent
// redirected back, as [Response.AssertRedirectBack] does, without
// validation errors.
func (res *Response) AssertRedirectBackWithoutErrors() *Response {
	res.t.Helper()

	return res.AssertRedirectBack().AssertValid()
}

// redirectsTo reports whether the request the test sent redirected to
// location, comparing them as URLs that the request's own URL resolves.
func (res *Response) redirectsTo(location string) bool {
	sent := res.sent()

	return sent.isRedirect() && res.resolve(sent.Header.Get("Location")) == res.resolve(location)
}

// resolve returns location as a whole URL, resolved against the URL of the
// request the test sent, as a browser resolves a redirect.
func (res *Response) resolve(location string) string {
	parsed, err := url.Parse(location)
	if err != nil {
		return location
	}

	return res.sent().url.ResolveReference(parsed).String()
}

func pathOf(location string) string {
	parsed, err := url.Parse(location)
	if err != nil {
		return location
	}
	if parsed.Host != "" && parsed.Path == "" {
		parsed.Path = "/"
	}
	parsed.Scheme, parsed.Host = "", ""

	return parsed.String()
}

// AssertInvalid checks that validation failed with an error for each of the
// fields: a 422 whose JSON lists them, or a redirect that flashed them to the
// session's default bag, as a form gets. After a redirect, it reads the
// errors that the request the test sent flashed.
func (res *Response) AssertInvalid(fields ...string) *Response {
	res.t.Helper()

	return res.assertInvalid(res.validationErrors(""), fields)
}

// AssertInvalidIn is [Response.AssertInvalid] for a form that puts its
// errors in a named bag with r.ValidateIn. A 422's JSON doesn't name the
// bag, so for one it checks the JSON's errors.
func (res *Response) AssertInvalidIn(bag string, fields ...string) *Response {
	res.t.Helper()

	return res.assertInvalid(res.validationErrors(bag), fields)
}

func (res *Response) assertInvalid(errors map[string][]string, fields []string) *Response {
	res.t.Helper()

	var missing []string
	for _, field := range fields {
		if len(errors[field]) == 0 {
			missing = append(missing, field)
		}
	}
	switch {
	case len(errors) == 0:
		res.fail("validation didn't fail")
	case len(missing) > 0:
		res.fail("validation has no error for %q", missing)
	}

	return res
}

// AssertInvalidMessage checks that validation failed with an error for the
// field whose message contains text, from a 422's JSON or a form's session
// as [Response.AssertInvalid] reads them.
func (res *Response) AssertInvalidMessage(field, text string) *Response {
	res.t.Helper()

	return res.assertInvalidMessage(res.validationErrors(""), field, text)
}

// AssertInvalidMessageIn is [Response.AssertInvalidMessage] for a form that
// puts its errors in a named bag with r.ValidateIn.
func (res *Response) AssertInvalidMessageIn(bag, field, text string) *Response {
	res.t.Helper()

	return res.assertInvalidMessage(res.validationErrors(bag), field, text)
}

func (res *Response) assertInvalidMessage(errors map[string][]string, field, text string) *Response {
	res.t.Helper()

	if !slices.ContainsFunc(errors[field], func(message string) bool { return strings.Contains(message, text) }) {
		res.fail("no error for %q contains %q", field, text)
	}

	return res
}

// AssertValid checks that validation passed for a form that uses the
// session's default bag: with no fields, that it has no errors at all, and
// with fields, that none of them has an error. A form that validates with
// r.ValidateIn puts its errors in a bag of its own, which
// [Response.AssertValidIn] checks.
func (res *Response) AssertValid(fields ...string) *Response {
	res.t.Helper()

	return res.assertValid(res.validationErrors(""), fields)
}

// AssertValidIn is [Response.AssertValid] for a form that puts its errors in
// a named bag with r.ValidateIn.
func (res *Response) AssertValidIn(bag string, fields ...string) *Response {
	res.t.Helper()

	return res.assertValid(res.validationErrors(bag), fields)
}

func (res *Response) assertValid(errors map[string][]string, fields []string) *Response {
	res.t.Helper()

	var invalid []string
	for _, field := range fields {
		if len(errors[field]) > 0 {
			invalid = append(invalid, field)
		}
	}
	switch {
	case res.Status == http.StatusUnprocessableEntity && len(errors) == 0:
		res.fail("validation failed with a 422 that has no JSON errors")
	case len(fields) == 0 && len(errors) > 0:
		res.fail("want validation to pass")
	case len(invalid) > 0:
		res.fail("validation has errors for %q", invalid)
	}

	return res
}

// validationErrors returns the errors of a failed validation, from a 422's
// JSON or from the bag's errors in the session after a redirect.
func (res *Response) validationErrors(bag string) map[string][]string {
	if res.Status == http.StatusUnprocessableEntity {
		var body struct {
			Errors map[string][]string `json:"errors"`
		}
		json.Unmarshal([]byte(res.Body), &body)
		return body.Errors
	}
	if sent := res.sent(); sent.isRedirect() && sent.Request != nil && sent.Request.HasSession() {
		return maps.Collect(sent.Request.Session().Errors(bag).All())
	}

	return nil
}

func (res *Response) isRedirect() bool {
	return res.Status >= 300 && res.Status < 400
}

// AssertHeader checks a header's value.
func (res *Response) AssertHeader(key, value string) *Response {
	res.t.Helper()

	if got := res.Header.Get(key); got != value {
		res.fail("header %s is %q, want %q", key, got, value)
	}

	return res
}

// AssertHeaderMissing checks that the response doesn't have the header.
func (res *Response) AssertHeaderMissing(key string) *Response {
	res.t.Helper()

	if values := res.Header.Values(key); len(values) > 0 {
		res.fail("header %s is %q, want it missing", key, values)
	}

	return res
}

// AssertHeaderPresent checks that the response has the header, with any
// value.
func (res *Response) AssertHeaderPresent(key string) *Response {
	res.t.Helper()

	if len(res.Header.Values(key)) == 0 {
		res.fail("want the header %s", key)
	}

	return res
}

// AssertHeaderContains checks that a header's value contains text, such as
// charset=utf-8 in a Content-Type.
func (res *Response) AssertHeaderContains(key, text string) *Response {
	res.t.Helper()

	if got := res.Header.Get(key); !strings.Contains(got, text) {
		res.fail("header %s is %q, want it to contain %q", key, got, text)
	}

	return res
}

// AssertDownload checks that the response is a download of a file named
// name, as web.Download and web.StreamDownload send one.
func (res *Response) AssertDownload(name string) *Response {
	res.t.Helper()

	disposition := res.Header.Get("Content-Disposition")
	kind, params, err := mime.ParseMediaType(disposition)
	switch {
	case disposition == "":
		res.fail("want a download of %q, but the response has no Content-Disposition header", name)
	case err != nil || kind != "attachment":
		res.fail("want a download of %q, but the Content-Disposition is %q", name, disposition)
	case params["filename"] != name:
		res.fail("want a download of %q, but it downloads %q", name, params["filename"])
	}

	return res
}

// AssertError checks that the response, or a redirect the client followed
// to reach it, was rendered from an error that matches target, as
// [errors.Is] matches it:
//
//	client.Post("/checkout", form).AssertStatus(402).AssertError(billing.ErrCardDeclined)
//
// To check an error's type, use [errors.AsType] on Cause.
func (res *Response) AssertError(target error) *Response {
	res.t.Helper()

	if !slices.ContainsFunc(res.chain(), func(hop *Response) bool { return errors.Is(hop.Cause, target) }) {
		res.fail("the response was rendered from %s, want %v", describeError(res.sent().Cause), target)
	}

	return res
}

// AssertReported checks that the request, or a redirect the client
// followed, reported an error that matches target, as [errors.Is] matches
// it, including one passed to Request.Report.
func (res *Response) AssertReported(target error) *Response {
	res.t.Helper()

	reported := res.reported()
	if !slices.ContainsFunc(reported, func(err error) bool { return errors.Is(err, target) }) {
		res.fail("the request reported %s, want %v among them", describeErrors(reported), target)
	}

	return res
}

// AssertErrorWhere checks that the response, or a redirect the client
// followed to reach it, was rendered from an error that is, or wraps, an E
// that passes check, as [errors.AsType] finds it:
//
//	res.AssertErrorWhere(func(err *billing.DeclinedError) bool { return err.Reason == "insufficient funds" })
func (res *Response) AssertErrorWhere[E error](check func(E) bool) *Response {
	res.t.Helper()

	var found []E
	for _, hop := range res.chain() {
		if err, ok := errors.AsType[E](hop.Cause); ok {
			found = append(found, err)
		}
	}
	switch {
	case len(found) == 0:
		res.fail("the response was rendered from %s, want a %s", describeError(res.sent().Cause), reflect.TypeFor[E]())
	case !slices.ContainsFunc(found, check):
		res.fail("the response was rendered from %s, which fails the check", describeError(found[0]))
	}

	return res
}

// AssertReportedWhere checks that the request, or a redirect the client
// followed, reported an error that is, or wraps, an E that passes check, as
// [errors.AsType] finds it. It matches what [Response.AssertErrorWhere]
// matches, for the errors the request reported, such as one a handler passed
// to Request.Report before it carried on:
//
//	res.AssertReportedWhere(func(err *httpclient.StatusError) bool { return err.Response.Status == 502 })
func (res *Response) AssertReportedWhere[E error](check func(E) bool) *Response {
	res.t.Helper()

	var found []E
	for _, reported := range res.reported() {
		if err, ok := errors.AsType[E](reported); ok {
			found = append(found, err)
		}
	}
	switch {
	case len(found) == 0:
		res.fail("the request reported %s, want a reported %s", describeErrors(res.reported()), reflect.TypeFor[E]())
	case !slices.ContainsFunc(found, check):
		res.fail("the request reported %s, which fails the check", describeError(found[0]))
	}

	return res
}

// AssertNotReported checks that neither the request nor a redirect the
// client followed reported an error that matches target, as [errors.Is]
// matches it, such as an error the application handles as an expected
// outcome. Errors of other kinds may have been reported.
func (res *Response) AssertNotReported(target error) *Response {
	res.t.Helper()

	if i := slices.IndexFunc(res.reported(), func(err error) bool { return errors.Is(err, target) }); i >= 0 {
		res.fail("the request reported %s, want no %v", describeError(res.reported()[i]), target)
	}

	return res
}

// AssertNothingReported checks that neither the request nor a redirect the
// client followed reported an error.
func (res *Response) AssertNothingReported() *Response {
	res.t.Helper()

	if reported := res.reported(); len(reported) > 0 {
		res.fail("the request reported %s, want none", describeErrors(reported))
	}

	return res
}

// reported returns the errors that the request and the redirects the client
// followed reported, in order.
func (res *Response) reported() []error {
	var reported []error
	for _, hop := range res.chain() {
		reported = append(reported, hop.Reported...)
	}

	return reported
}

func describeError(err error) string {
	if err == nil {
		return "no error"
	}

	return fmt.Sprintf("%T %q", err, err.Error())
}

func describeErrors(errs []error) string {
	if len(errs) == 0 {
		return "no errors"
	}
	described := make([]string, len(errs))
	for i, err := range errs {
		described[i] = describeError(err)
	}

	return strings.Join(described, ", ")
}

// AssertRenders checks that the body is the view named name, rendered with
// data the way the response's view rendered: with the request's helpers,
// the context its middleware gave it, and the same fragments. It checks the
// view and the data the handler gave it in one assertion:
//
//	client.Get("/posts/1").AssertRenders("posts.show", post)
func (res *Response) AssertRenders(name string, data any) *Response {
	res.t.Helper()

	if res.Request == nil {
		res.fail("the handler isn't an application, so its view can't be rendered again")
		return res
	}
	want, err := res.Request.Rerender(name, data)
	if errors.Is(err, web.ErrNoView) {
		res.fail("the response rendered no view")
		return res
	}
	if err != nil {
		res.fail("the expected view failed to render: %v", err)
		return res
	}
	if got := res.Body; got != string(want) {
		res.t.Errorf("the response rendered another view, or the same view with other data\n%s\nthe response is %d %s",
			firstDifference(string(want), got), res.Status, http.StatusText(res.Status))
	}

	return res
}

// firstDifference shows where want and got first differ, with some of
// what comes before.
func firstDifference(want, got string) string {
	at := 0
	for at < len(want) && at < len(got) && want[at] == got[at] {
		at++
	}
	start := max(at-40, 0)
	window := func(s string) string {
		end := min(at+80, len(s))
		if start >= len(s) {
			return "(ends here)"
		}
		prefix := ""
		if start > 0 {
			prefix = "..."
		}

		return prefix + s[start:end]
	}

	return fmt.Sprintf("they differ at byte %d:\nwant: %s\ngot:  %s", at, window(want), window(got))
}

// AssertSee checks that the body contains text, as written or as
// html/template escapes it, so O'Brien matches a page that shows the name.
func (res *Response) AssertSee(text string) *Response {
	res.t.Helper()

	if !res.contains(text) {
		res.fail("body doesn't contain %q", text)
	}

	return res
}

// AssertDontSee checks that the body doesn't contain text, as written or as
// html/template escapes it.
func (res *Response) AssertDontSee(text string) *Response {
	res.t.Helper()

	if res.contains(text) {
		res.fail("body contains %q", text)
	}

	return res
}

// AssertSeeInOrder checks that the body contains the texts in order, such
// as a list sorted by date. Each text matches as written or as
// html/template escapes it, as with [Response.AssertSee].
func (res *Response) AssertSeeInOrder(texts ...string) *Response {
	res.t.Helper()

	rest := res.Body
	for _, text := range texts {
		end := -1
		for _, form := range []string{text, escaper.Replace(text)} {
			if at := strings.Index(rest, form); at >= 0 && (end < 0 || at+len(form) < end) {
				end = at + len(form)
			}
		}
		if end < 0 {
			res.fail("body doesn't contain %q in order: %q isn't after those before it", texts, text)
			return res
		}
		rest = rest[end:]
	}

	return res
}

// AssertSeeHTML checks that the body contains markup exactly as written.
func (res *Response) AssertSeeHTML(markup string) *Response {
	res.t.Helper()

	if !strings.Contains(res.Body, markup) {
		res.fail("body doesn't contain %q", markup)
	}

	return res
}

// AssertDontSeeHTML checks that the body doesn't contain markup exactly as
// written.
func (res *Response) AssertDontSeeHTML(markup string) *Response {
	res.t.Helper()

	if strings.Contains(res.Body, markup) {
		res.fail("body contains %q", markup)
	}

	return res
}

// escaper escapes text as html/template does in a page's text and quoted
// attributes.
var escaper = strings.NewReplacer(`"`, "&#34;", "&", "&amp;", "'", "&#39;", "+", "&#43;", "<", "&lt;", ">", "&gt;")

func (res *Response) contains(text string) bool {
	return strings.Contains(res.Body, text) || strings.Contains(res.Body, escaper.Replace(text))
}

// AssertCookie checks the value of a cookie the response sets, as the
// application gave it.
func (res *Response) AssertCookie(name, value string) *Response {
	res.t.Helper()

	switch set := res.Cookie(name); {
	case set == nil:
		res.fail("the response doesn't set the cookie %q", name)
	case removes(set):
		res.fail("the response removes the cookie %q, want it set to %q", name, value)
	case set.Value != value:
		res.fail("the cookie %q is %q, want %q", name, set.Value, value)
	}

	return res
}

// AssertCookieExpired checks that the response removes the cookie from the
// browser.
func (res *Response) AssertCookieExpired(name string) *Response {
	res.t.Helper()

	switch set := res.Cookie(name); {
	case set == nil:
		res.fail("the response doesn't mention the cookie %q, want it removed", name)
	case !removes(set):
		res.fail("the response sets the cookie %q, want it removed", name)
	}

	return res
}

// AssertCookiePresent checks that the response sets the cookie, with any
// value, and doesn't remove it.
func (res *Response) AssertCookiePresent(name string) *Response {
	res.t.Helper()

	switch set := res.Cookie(name); {
	case set == nil:
		res.fail("the response doesn't set the cookie %q", name)
	case removes(set):
		res.fail("the response removes the cookie %q, want it set", name)
	}

	return res
}

// AssertCookieMissing checks that the response neither sets nor removes the
// cookie.
func (res *Response) AssertCookieMissing(name string) *Response {
	res.t.Helper()

	if res.Cookie(name) != nil {
		res.fail("the response sets the cookie %q, want it missing", name)
	}

	return res
}

// AssertSessionHas checks the value at key in the session once the request
// the test sent has finished, before the client followed its redirect.
// Flash data for the next request is there too.
func (res *Response) AssertSessionHas(key string, want any) *Response {
	res.t.Helper()

	if !res.hasSession() {
		return res
	}

	session := res.sent().Request.Session()
	if !session.Exists(key) {
		res.fail("the session has nothing at %q; it holds %v", key, session.All())
		return res
	}
	if diff := cmp.Diff(normalize(res.t, want), normalize(res.t, session.Get(key))); diff != "" {
		res.fail("session value at %q differs (-want +got):\n%s", key, diff)
	}

	return res
}

// AssertSessionMissing checks that the session has nothing at key.
func (res *Response) AssertSessionMissing(key string) *Response {
	res.t.Helper()

	if session := res.sent().Request; res.hasSession() && session.Session().Exists(key) {
		res.fail("the session has %v at %q, want nothing", session.Session().Get(key), key)
	}

	return res
}

// AssertSessionPresent checks that the session has a value at key, other
// than nil, once the request the test sent has finished. Flash data for the
// next request counts.
func (res *Response) AssertSessionPresent(key string) *Response {
	res.t.Helper()

	if res.hasSession() && res.sent().Request.Session().Get(key) == nil {
		res.fail("the session has nothing at %q; it holds %v", key, res.sent().Request.Session().All())
	}

	return res
}

// AssertSessionWhere checks that the value at key in the session decodes
// into a T that passes check, as the next request would read it back:
//
//	res.AssertSessionWhere("cart.items", func(items []int) bool { return slices.Contains(items, 7) })
func (res *Response) AssertSessionWhere[T any](key string, check func(T) bool) *Response {
	res.t.Helper()

	if !res.hasSession() {
		return res
	}
	session := res.sent().Request.Session()
	if !session.Exists(key) {
		res.fail("the session has nothing at %q; it holds %v", key, session.All())
		return res
	}
	if problem := passes(normalize(res.t, session.Get(key)), check); problem != "" {
		res.fail("the session value at %q %s", key, problem)
	}

	return res
}

// AssertSessionHasInput checks the old input that the request the test
// sent flashed for the next page's form, at a dot path, as a failed
// validation and Session.FlashInput flash it:
//
//	client.Post("/sign-up", form).
//		AssertSessionHasInput("email", "taylor@laravel.com").
//		AssertSessionMissingInput("password")
func (res *Response) AssertSessionHasInput(key string, want any) *Response {
	res.t.Helper()

	if !res.hasSession() {
		return res
	}
	got, ok := res.sent().Request.Session().OldInput(key)
	if !ok {
		res.fail("the request flashed no old input at %q", key)
		return res
	}
	if diff := cmp.Diff(normalize(res.t, want), normalize(res.t, got)); diff != "" {
		res.fail("old input at %q differs (-want +got):\n%s", key, diff)
	}

	return res
}

// AssertSessionMissingInput checks that the request the test sent flashed
// no old input at a dot path, such as for a password field.
func (res *Response) AssertSessionMissingInput(key string) *Response {
	res.t.Helper()

	if !res.hasSession() {
		return res
	}
	if got, ok := res.sent().Request.Session().OldInput(key); ok {
		res.fail("the request flashed %v as old input at %q, want nothing", got, key)
	}

	return res
}

func (res *Response) hasSession() bool {
	res.t.Helper()

	if sent := res.sent(); sent.Request == nil || !sent.Request.HasSession() {
		res.fail("the request had no session: its route needs the StartSession middleware")
		return false
	}

	return true
}

// fail reports a failed assertion, followed by the response's summary so the
// failure explains itself.
func (res *Response) fail(format string, args ...any) {
	res.t.Helper()

	res.t.Errorf(format+"\n%s", append(args, res.summary())...)
}

// summary describes the response for a failure message: its status, where
// it redirects, its body, and the validation errors it carries.
func (res *Response) summary() string {
	var summary string
	for _, hop := range res.Redirects {
		summary += fmt.Sprintf("the client followed %d %s to %s\n", hop.Status, http.StatusText(hop.Status), hop.Header.Get("Location"))
	}
	summary += fmt.Sprintf("the response is %d %s", res.Status, http.StatusText(res.Status))
	if location := res.Header.Get("Location"); location != "" {
		summary += ", redirecting to " + location
	}
	if res.Body != "" {
		summary += "\nbody: " + excerpt(res.Body)
	}
	if errors := res.validationErrors(""); len(errors) > 0 {
		summary += fmt.Sprintf("\nvalidation errors: %v", errors)
	}
	if cause := res.sent().Cause; cause != nil {
		summary += "\nrendered from the error: " + describeError(cause)
	}

	return summary
}

// excerpt shortens a body so a failure stays readable. A page starts at its
// <body>, past the styles in its head.
func excerpt(body string) string {
	if start := strings.Index(body, "<body"); start >= 0 {
		body = body[start:]
	}

	const limit = 600
	if len(body) <= limit {
		return body
	}

	return body[:limit] + "…"
}
