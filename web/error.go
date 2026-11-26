package web

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/internal/cloud"
	"go.laravel.com/internal/dot"
	"go.laravel.com/validation"
)

// ErrShutdown is the context cancellation cause used when the server's
// graceful shutdown deadline expires while a request or background task is
// still running.
var ErrShutdown = errors.New("web: the server shut down while the request was in progress")

// Error is an error carrying an HTTP status code, an optional visitor-facing
// message, optional response headers, and an optional underlying cause:
//
//	return &web.Error{Status: http.StatusNotFound}
//
// Handlers can return a status directly with [Abort] or [Abortf]. Any custom
// error type can also choose its HTTP status by implementing StatusCode() int
// and attach response headers by implementing Header() http.Header. Errors
// without an HTTP status render as 500 Internal Server Error.
type Error struct {
	// Status is the HTTP status code for the rendered response.
	Status int
	// Message is the visitor-facing message. When empty, the standard HTTP
	// status text (such as "Not Found") is used.
	Message string
	// Header holds additional headers merged onto the rendered error response.
	Header http.Header
	// Err is the underlying cause. It is logged and reported for 5xx errors
	// but never shown to visitors outside debug mode.
	Err error
}

// Fail turns err into an error [*Response] that [Handler.Respond] renders as
// an HTML error page, a JSON error payload, or a form validation redirect:
//
//	if err != nil {
//		return web.Fail(err)
//	}
//
// Server errors (5xx) are reported automatically, except for an [*Error]
// without an underlying Err (which represents an explicit status chosen by the
// handler). Outside debug mode, server error responses display only "Server
// Error". In debug mode, they include the error message, Go type, and any
// panic stack trace.
//
// Errors caused by request context cancellation are not reported: client
// disconnects log status 499, and route timeouts or server shutdown deadlines
// render 503 Service Unavailable. Reported error logs include the caller's
// file and line as "location".
//
// When a unit test invokes a handler directly without a [Kernel], the returned
// [*Response] has Status set to [StatusOf](err) and [Response.Cause] returns
// err.
func Fail(err error) *Response {
	return fail(err)
}

// fail returns the response for err, which Fail, Abort, or Abortf return.
// A server error's response holds the stack that called them, for its
// report.
func fail(err error) *Response {
	if err == nil {
		err = errors.New("web: Fail needs an error, but it was given nil")
	}

	res := newResponse("", nil)
	res.Status, res.err = StatusOf(err), err
	if isFault(err) {
		// Skip runtime.Callers, fail, and the exported function...
		res.callers = make([]uintptr, maxCallers)
		res.callers = res.callers[:runtime.Callers(3, res.callers)]
	}

	return res
}

// maxCallers is the most frames of a stack that a report holds.
const maxCallers = 64

// location returns the file and line of the innermost of callers, such as
// /app/routes/web.go:12, or "".
func location(callers []uintptr) string {
	if len(callers) == 0 {
		return ""
	}
	f, _ := runtime.CallersFrames(callers).Next()

	return f.File + ":" + strconv.Itoa(f.Line)
}

// Abort returns a failed [*Response] for the given HTTP status code:
//
//	return web.Abort(http.StatusNotFound)
func Abort(status int) *Response {
	return fail(&Error{Status: status})
}

// Abortf returns a failed [*Response] for status with a formatted
// visitor-facing message built via [Errorf]. Any error wrapped with %w is
// preserved as the underlying cause.
func Abortf(status int, format string, args ...any) *Response {
	return fail(Errorf(status, format, args...))
}

// Errorf returns an [*Error] with status and a formatted visitor-facing
// message, for code below the handler that returns an error rather than a
// [*Response]:
//
//	if ticket.Status == models.StatusResolved {
//		return web.Errorf(http.StatusConflict, "Ticket #%d is already resolved.", ticket.ID)
//	}
//
// Pass the returned error to [Fail] (directly or wrapped) to send that status
// and message. Wrapping an error with %w sets [Error.Err], causing 5xx errors
// to be reported as faults.
func Errorf(status int, format string, args ...any) error {
	err := fmt.Errorf(format, args...)

	return &Error{Status: status, Message: err.Error(), Err: errors.Unwrap(err)}
}

// Error returns e.Message, or the status text combined with e.Err (such as
// "Bad Gateway: dial tcp: connection refused") when Message is empty. Visitors
// see only Message or the standard status text.
func (e *Error) Error() string {
	if e.Message == "" && e.Err != nil {
		return statusText(e.Status) + ": " + e.Err.Error()
	}

	return cmp.Or(e.Message, statusText(e.Status))
}

// Unwrap returns the underlying cause e.Err.
func (e *Error) Unwrap() error {
	return e.Err
}

// StatusCode returns e.Status.
func (e *Error) StatusCode() int {
	return e.Status
}

// InputError reports validation or type-binding failures on request input.
// JSON requests receive a 422 Unprocessable Entity payload listing each
// field's errors, while browser requests on routes with a session redirect
// back with flashed errors and old input.
type InputError struct {
	// Fields lists the invalid fields and their error messages in declaration
	// order.
	Fields validation.Errors
	// Bag names the error bag for pages with multiple forms. Empty uses the
	// default bag.
	Bag string
}

// Error returns the first validation message followed by the count of
// remaining errors, such as "The title field is required. (and 2 more errors)".
func (e *InputError) Error() string {
	var messages []string
	for _, field := range e.Fields {
		messages = append(messages, field.Messages...)
	}

	switch len(messages) {
	case 0:
		return "The given data was invalid."
	case 1:
		return messages[0]
	case 2:
		return messages[0] + " (and 1 more error)"
	}

	return fmt.Sprintf("%s (and %d more errors)", messages[0], len(messages)-1)
}

// StatusCode returns [http.StatusUnprocessableEntity] (422).
func (e *InputError) StatusCode() int {
	return http.StatusUnprocessableEntity
}

// PanicError wraps a panic recovered by the [Kernel] from a handler,
// middleware, or background task, rendering as a 500 Internal Server Error.
type PanicError struct {
	// Value is the argument passed to panic.
	Value any
	// Stack is the stack trace captured when the panic was recovered.
	Stack []byte
}

// Error formats the recovered panic value as "panic: <value>".
func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v", e.Value)
}

// Unwrap returns e.Value if it implements error, or nil otherwise.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)

	return err
}

func recovered(value any) error {
	// The server uses this panic to abort a response, so it must keep going.
	if value == http.ErrAbortHandler {
		panic(value)
	}

	return &PanicError{Value: value, Stack: debug.Stack()}
}

// Responder is an error that renders its own [*Response]. If Respond returns
// nil or a response that fails to finish, the [Kernel] falls back to default
// error rendering.
type Responder interface {
	Respond(r *Request) *Response
}

// Errors configures how an application ignores, reports, and renders errors.
// Every field is optional.
type Errors struct {
	// Ignore returns true for server errors that should not be logged or
	// reported. Client errors (4xx), [*Error] values without a cause, and
	// client-disconnect errors are already skipped.
	Ignore func(err error) bool
	// Report runs after a server error is logged, allowing you to forward
	// errors to an external tracker. During HTTP requests, ctx is the
	// [*Request].
	Report func(ctx context.Context, err error)
	// Render returns a custom [*Response] for err, or nil to use default
	// rendering. If the returned response fails to finish, default rendering
	// is used instead.
	Render func(r *Request, err error) *Response
	// Respond intercepts every rendered error response (including defaults)
	// and returns the final [*Response] to send. If the returned response is
	// nil or fails to finish, res is sent unchanged.
	Respond func(r *Request, res *Response, err error) *Response
	// DontFlash lists input field dot paths (such as "ssn" or "card.number")
	// excluded from flashed old input on validation redirects and
	// [Response.WithInput]. Password fields (password, password_confirmation,
	// current_password) are always excluded.
	DontFlash []string
}

// StatusOf returns the HTTP status code that err renders with, defaulting to
// [http.StatusInternalServerError] (500) when no error in err's chain sets a
// 4xx or 5xx status.
func StatusOf(err error) int {
	status, _ := statusSource(err)

	return status
}

// statusSource returns err's status, and the error in its chain that chose
// it. The error is nil when nothing chose one, for a 500.
func statusSource(err error) (int, error) {
	if withStatus, ok := errors.AsType[interface {
		error
		StatusCode() int
	}](err); ok {
		if status := withStatus.StatusCode(); status >= 400 && status < 600 {
			return status, withStatus
		}
	}

	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, tooLarge
	}

	return http.StatusInternalServerError, nil
}

func statusText(status int) string {
	switch status {
	case 419:
		return "Page Expired"
	case http.StatusInternalServerError:
		return "Server Error"
	}

	return cmp.Or(http.StatusText(status), "Error")
}

// statusClientClosed is the status the request log shows for a visitor who
// left before the response was ready. It is nginx's, and no client reads it.
const statusClientClosed = 499

// renderError returns the response for err, and reports err when it is a
// fault. callers are the frames that called Fail, or nil.
func (k *Kernel) renderError(r *Request, err error, callers []uintptr) *Response {
	r.state.captured.record(func() { r.state.captured.Cause = err })

	if ctx := r.Context(); ctx.Err() != nil && (errors.Is(err, ctx.Err()) || errors.Is(err, context.Cause(ctx))) {
		// The error is the request ending, which is the fault, if any, of
		// what ended it: a route's timeout reports itself, and a visitor
		// leaving or the server shutting down isn't one.
		cause := context.Cause(ctx)
		if cause == context.Canceled {
			res := newResponse("", nil)
			res.Status = statusClientClosed

			return res
		}
		err = &Error{Status: http.StatusServiceUnavailable, Err: cause}
	} else if isFault(err) {
		k.report(r, err, false, callers)
	}

	res := k.errorResponse(r, err)
	// An error with a Header method, such as a rate limit's, adds its
	// headers to whichever response renders it.
	if withHeader, ok := errors.AsType[interface {
		error
		Header() http.Header
	}](err); ok {
		maps.Copy(res.Header, withHeader.Header())
	}
	if k.Errors.Respond != nil {
		if adjusted := k.Errors.Respond(r, res, err); adjusted != nil && adjusted.finish(r) == nil {
			res = adjusted
		}
	}

	return res
}

// isFault reports whether err is the application's fault, and so is
// reported: a server error, other than an [Error] without a cause, whose
// status the handler chose with [Abort].
func isFault(err error) bool {
	var withStatus *Error
	if errors.As(err, &withStatus) && withStatus.Err == nil {
		return false
	}

	return StatusOf(err) >= 500
}

// Report logs err and invokes [Errors.Report] without failing the current
// request. Non-fault errors (such as 404 or an [*Error] without a cause) are
// ignored.
func (r *Request) Report(err error) {
	if isFault(err) {
		r.state.kernel.report(r, err, true, nil)
	}
}

// report sends err to Laravel Cloud, logs it, and passes it to the report
// hook. ctx is a *Request during a request, which adds the request's method
// and path to the log line and records err for a test. handled says the
// application reported err itself, callers are the frames that failed with
// err, from the innermost, or nil, and attrs go on the log line. Once
// Laravel Cloud has err, it isn't logged, unless Laravel Cloud says to log
// it too.
func (k *Kernel) report(ctx context.Context, err error, handled bool, callers []uintptr, attrs ...any) {
	if k.Errors.Ignore != nil && k.Errors.Ignore(err) {
		return
	}

	r, isRequest := ctx.(*Request)
	if isRequest {
		r.state.captured.record(func() { r.state.captured.Reported = append(r.state.captured.Reported, err) })
		attrs = append([]any{"method", r.Method, "path", r.URL.Path}, attrs...)
	}
	if at := location(callers); at != "" {
		attrs = append(attrs, "location", at)
	}
	stack := cloud.Stack(ctx)
	if panicked, ok := errors.AsType[*PanicError](err); ok {
		stack = panicked.Stack
		attrs = append(attrs, "stack", string(stack))
	}

	sent := false
	if reporter := k.cloudReporter(); reporter != nil {
		report := cloud.Report{Err: err, Handled: handled, Stack: stack, Callers: callers}
		if isRequest {
			report.Request = cloudRequest(r)
		}
		if handled && stack == nil && callers == nil {
			report.Callers = make([]uintptr, maxCallers)
			report.Callers = report.Callers[:runtime.Callers(2, report.Callers)]
		}
		sent = reporter.Report(ctx, report)
	}
	if !sent {
		k.logger().ErrorContext(ctx, err.Error(), attrs...)
	}
	if k.Errors.Report != nil {
		k.Errors.Report(ctx, err)
	}
}

// cloudReporter returns the reporter that sends errors to Laravel Cloud, or
// nil when Laravel Cloud doesn't receive them.
func (k *Kernel) cloudReporter() *cloud.Reporter {
	k.init()

	return k.cloud
}

// cloudRequest describes r as Laravel Cloud's exceptions page shows it.
func cloudRequest(r *Request) *cloud.Request {
	request := &cloud.Request{
		ReceivedAt: r.state.received,
		Method:     r.Method,
		URL:        r.FullURL(),
		IP:         r.IP(),
		Header:     r.Header,
		Input:      r.All,
	}
	if route := r.Route(); route.URI != "" {
		request.Route = &cloud.Route{Name: route.Name, Methods: route.Methods, Domain: route.Domain, Path: route.URI, Action: route.Handler}
	}
	if guard := authguard.Find(r.Context()); guard != nil {
		request.UserID = guard.UserID()
	}

	return request
}

func (k *Kernel) errorResponse(r *Request, err error) *Response {
	if k.Errors.Render != nil {
		if res := k.Errors.Render(r, err); res != nil && res.finish(r) == nil {
			return res
		}
	}

	var responder Responder
	if errors.As(err, &responder) {
		// A responder that fails falls through to the default page.
		if res := responder.Respond(r); res != nil && res.finish(r) == nil {
			return res
		}
	}

	var invalid *InputError
	if errors.As(err, &invalid) && r.HasSession() && !r.ExpectsJSON() {
		return redirectInvalid(r, invalid)
	}

	status := StatusOf(err)
	message := PublicMessage(r, err)
	var detail *errorDetail
	if status >= 500 && k.config().App.Debug {
		detail = detailOf(err)
	}

	var res *Response
	switch {
	case r.ExpectsJSON():
		res = JSON(errorJSON(err, message, detail))
	case detail != nil:
		res = HTML(errorPage(status, message, detail))
	default:
		if res = k.errorView(r, status, message); res == nil {
			res = HTML(errorPage(status, message, nil))
		}
	}
	res.Status = status
	res.cause = err
	var withStatus *Error
	if errors.As(err, &withStatus) {
		maps.Copy(res.Header, withStatus.Header)
	}

	return res
}

// redirectInvalid sends a form back where it came from, with its errors and
// input flashed, so the form shows both.
func redirectInvalid(r *Request, invalid *InputError) *Response {
	r.Session().FlashErrors(invalid.Bag, invalid.Fields)
	r.flashInput(r.All())

	// The previous URL comes from a header or the session, which can't
	// hold a line break, so finishing the redirect can't fail.
	res := Back()
	res.finish(r)

	return res
}

// flashInput flashes input to the session as old input, without the fields
// the application never flashes.
func (r *Request) flashInput(input map[string]any) {
	if fields := r.state.kernel.Errors.DontFlash; len(fields) > 0 {
		input = dot.Clone(input)
		for _, field := range fields {
			dot.Forget(input, field)
		}
	}
	r.Session().FlashInput(input)
}

// PublicMessage returns the visitor-facing message for err: the message from
// the error in err's chain that chose its HTTP status, stripping outer
// wrapping context (so a 404 wrapped with "loading post 7: %w" yields "Not
// Found"). Outside debug mode, server errors return "Server Error" and
// [sql.ErrNoRows] returns "Not Found" to avoid exposing internal details. In
// debug mode, unannotated server errors return err.Error().
func PublicMessage(r *Request, err error) string {
	status, source := statusSource(err)
	debug := config.From(r).App.Debug
	switch {
	case status >= 500 && !debug:
		return "Server Error"
	case source == nil:
		return err.Error()
	case errors.Is(source, sql.ErrNoRows) && !debug:
		return statusText(http.StatusNotFound)
	}
	if withStatus, ok := source.(*Error); ok {
		return cmp.Or(withStatus.Message, statusText(withStatus.Status))
	}

	return source.Error()
}

// errorDetail is what debug mode shows of a server error.
type errorDetail struct {
	kind  string
	stack string
}

func detailOf(err error) *errorDetail {
	detail := &errorDetail{kind: fmt.Sprintf("%T", err)}
	var panicked *PanicError
	if errors.As(err, &panicked) {
		detail.stack = string(panicked.Stack)
	}

	return detail
}

func errorJSON(err error, message string, detail *errorDetail) map[string]any {
	body := map[string]any{"message": message}

	var invalid *InputError
	if errors.As(err, &invalid) {
		body["errors"] = invalid.Fields
	}

	if detail != nil {
		body["exception"] = detail.kind
		if detail.stack != "" {
			body["trace"] = strings.Split(strings.TrimSpace(detail.stack), "\n")
		}
	}

	return body
}

var errorTemplate = template.Must(template.New("error").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center; font-family: ui-sans-serif, system-ui, sans-serif; color: #6b7280; background: #f9fafb; }
main { max-width: 60rem; padding: 2rem; }
h1 { display: flex; gap: 1rem; margin: 0; font-size: 1.125rem; font-weight: 400; letter-spacing: .05em; text-transform: uppercase; }
h1 span + span { padding-left: 1rem; border-left: 1px solid #9ca3af; }
p { color: #111827; }
pre { padding: 1rem; overflow: auto; font-size: .8125rem; color: #111827; background: #f3f4f6; border-radius: .5rem; }
@media (prefers-color-scheme: dark) { body { color: #9ca3af; background: #111827; } p, pre { color: #f3f4f6; } pre { background: #1f2937; } }
</style>
</head>
<body>
<main>
<h1><span>{{.Status}}</span><span>{{.Title}}</span></h1>
{{if .Detail}}<p>{{.Detail}}</p>{{end}}
{{if .Type}}<p><code>{{.Type}}</code></p>{{end}}
{{if .Stack}}<pre>{{.Stack}}</pre>{{end}}
</main>
</body>
</html>
`))

func errorPage(status int, message string, detail *errorDetail) string {
	page := struct {
		Status                     int
		Title, Detail, Type, Stack string
	}{Status: status, Title: statusText(status)}

	if message != page.Title {
		page.Detail = message
	}
	if detail != nil {
		page.Type, page.Stack = detail.kind, detail.stack
	}

	var html strings.Builder
	if err := errorTemplate.Execute(&html, page); err != nil {
		return statusText(status)
	}

	return html.String()
}
