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

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/authguard"
	"github.com/laravel/go-framework/internal/cloud"
	"github.com/laravel/go-framework/internal/dot"
	"github.com/laravel/go-framework/validation"
)

// ErrShutdown is the cause of a request's context ending when the server's
// shutdown deadline passes with the request still in progress.
var ErrShutdown = errors.New("web: the server shut down while the request was in progress")

// An Error is an error with an HTTP status. Code that returns an error
// builds one to choose the status of the response it becomes:
//
//	return &web.Error{Status: http.StatusNotFound}
//
// A handler responds with a status directly with [Abort]. Any error can
// choose its status by having a StatusCode() int method, and add headers to
// its response with a Header() http.Header method. An error without a
// status is a 500.
type Error struct {
	// Status is the response's status code.
	Status int
	// Message is shown to the visitor. When it is empty, the status's
	// standard text is shown, such as "Not Found".
	Message string
	// Header is added to the response.
	Header http.Header
	// Err is the error that caused this one, if any. It is logged, but
	// not shown to the visitor.
	Err error
}

// Fail returns the response for err: the error page, the JSON error, or a
// form's redirect back, as [Handler.Respond] renders any error. A server
// error is reported, unless it is an [Error] without a cause, which is a
// status the handler chose. Use it to return an error from a handler:
//
//	if err != nil {
//		return web.Fail(err)
//	}
//
// Outside debug mode, a server error's response says only "Server Error".
// In debug mode, it shows the error's message and Go type, and a panic's
// stack, which JSON holds in its exception and trace keys.
//
// An error that the end of the request's context caused isn't reported. When
// the visitor left, the request log shows the status 499 and nobody reads
// the response. When a route's timeout or the server's shutdown deadline
// ended the context, the response is a 503.
//
// A reported error's log line has the file and line that called Fail, as
// its location.
//
// A test that calls a handler itself gets the response before it is
// rendered: its Status is [StatusOf] err, and [Response.Cause] returns err.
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

// Abort returns the error response for the given status, such as a 404:
//
//	return web.Abort(http.StatusNotFound)
func Abort(status int) *Response {
	return fail(&Error{Status: status})
}

// Abortf returns the error response for the given status, with a formatted
// message for the visitor, as [Errorf] builds the error. An error argument
// formatted with %w is kept as the cause.
func Abortf(status int, format string, args ...any) *Response {
	return fail(Errorf(status, format, args...))
}

// Errorf returns an [Error] with the status and a formatted message for
// the visitor, for code below the handler that returns an error rather
// than a response, such as a function that resolves a ticket:
//
//	if ticket.Status == models.StatusResolved {
//		return web.Errorf(http.StatusConflict, "Ticket #%d is already resolved.", ticket.ID)
//	}
//
// The handler passes it to [Fail], wrapped or not, and responds with the
// status and the message. An error argument formatted with %w is kept as
// the cause, which makes the error a fault that Laravel reports.
func Errorf(status int, format string, args ...any) error {
	err := fmt.Errorf(format, args...)

	return &Error{Status: status, Message: err.Error(), Err: errors.Unwrap(err)}
}

// Error returns Message, or else the status's text and the cause, as in
// "Bad Gateway: dial tcp: connection refused", so a reported error says
// what failed. The visitor sees only Message or the status's text.
func (e *Error) Error() string {
	if e.Message == "" && e.Err != nil {
		return statusText(e.Status) + ": " + e.Err.Error()
	}

	return cmp.Or(e.Message, statusText(e.Status))
}

func (e *Error) Unwrap() error {
	return e.Err
}

// StatusCode returns the error's status.
func (e *Error) StatusCode() int {
	return e.Status
}

// An InputError says which fields of a request's input are invalid. A
// request that expects JSON receives a 422 that lists each field's messages.
// A browser on a route with a session is sent back to the form, with the
// errors and its input flashed to the session.
type InputError struct {
	// Fields are the invalid fields with their messages, in the order the
	// form declares them.
	Fields validation.Errors
	// Bag names the form whose errors these are, on a page with several.
	// Empty means the default bag.
	Bag string
}

// Error returns the first message and a count of the rest, such as "The
// title field is required. (and 2 more errors)".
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

func (e *InputError) StatusCode() int {
	return http.StatusUnprocessableEntity
}

// A PanicError is a panic in a handler or middleware, which the kernel
// recovers and turns into a 500.
type PanicError struct {
	// Value is what the code panicked with.
	Value any
	// Stack is the stack of the goroutine that panicked.
	Stack []byte
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v", e.Value)
}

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

// A Responder is an error that builds its own response. The kernel calls
// Respond in place of its own error page. When Respond returns nil, or a
// response that fails to render, the error renders as any other does.
type Responder interface {
	Respond(r *Request) *Response
}

// Errors customizes how the application reports and renders errors. Every
// field is optional.
type Errors struct {
	// Ignore reports whether err should go unreported. Only server errors
	// are reported to begin with, and not an [Error] without a cause, nor
	// an error that the visitor leaving caused. A route's timeout is
	// reported once, as a 503.
	Ignore func(err error) bool
	// Report is called with each reported error, after it is logged. Send it
	// to your error tracker here. ctx is the context the error was reported
	// with. During a request, it is the *Request, so the hook may read the
	// route with a type assertion.
	Report func(ctx context.Context, err error)
	// Render returns the response for err, or nil to use the default. When
	// its response fails to render, such as JSON that doesn't encode, the
	// default is used.
	Render func(r *Request, err error) *Response
	// Respond is called with every error response, the default ones
	// included, and returns the response to send. When that response fails
	// to finish, such as a redirect to a URL that isn't valid, the error's
	// own response is sent.
	Respond func(r *Request, res *Response, err error) *Response
	// DontFlash names input fields that are never flashed as old input,
	// such as "ssn" or "card.number", when an invalid form goes back or a
	// response flashes input with [Response.WithInput]. The password,
	// password_confirmation, and current_password fields never are.
	DontFlash []string
}

// StatusOf returns the status an error responds with.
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

// Report reports an error without failing the request: it is logged and
// passed to the application's report hook, as a returned server error is.
// An error that wouldn't be reported if a handler failed with it, such as
// a 404, isn't reported.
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

// PublicMessage returns the message an error's response shows the visitor:
// the text of the error that chose the status, without the context wrapped
// around it, so a 404 wrapped as "loading post 7: %w" shows "Not Found". An
// [Error] shows its Message, or else its status's text. Outside debug mode,
// a server error shows "Server Error", and a database row that isn't found
// shows "Not Found", since its text names the table. In debug mode, a server
// error that nothing gave a status shows its whole text.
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
