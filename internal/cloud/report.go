package cloud

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/values"
	"github.com/laravel/go-framework/str"
)

// A Reporter sends reported errors to Laravel Cloud's exceptions page, with
// the payload Laravel Classic sends.
type Reporter struct {
	socket         *Socket
	config         config.CloudExceptions
	basePath       string
	commandTraceID string
}

// NewReporter returns the reporter for cfg, or nil when Laravel Cloud
// doesn't receive errors.
func NewReporter(cfg *config.Config) *Reporter {
	if cfg.Cloud.Exceptions == nil {
		return nil
	}
	basePath, err := filepath.Abs(cfg.App.BasePath)
	if err != nil {
		basePath = cfg.App.BasePath
	}

	return &Reporter{
		socket:         SocketAt(cfg.Cloud.Socket),
		config:         *cfg.Cloud.Exceptions,
		basePath:       basePath,
		commandTraceID: CommandTraceID(cfg.Cloud.CommandUUID),
	}
}

// A Report is an error and what's known about where it happened.
type Report struct {
	Err error
	// Handled says the application reported the error itself, rather than
	// failing the work it did.
	Handled bool
	// Request is the request the error happened in, or nil.
	Request *Request
	// Stack is the stack of a goroutine that panicked, as debug.Stack
	// writes it, or nil.
	Stack []byte
	// Callers are the frames that called Fail with the error, or that
	// reported a handled error, from the innermost, or nil.
	Callers []uintptr
}

// A Request is the request an error happened in.
type Request struct {
	ReceivedAt time.Time
	Method     string
	URL        string
	IP         string
	Header     http.Header
	// Route is the route that matched, or nil.
	Route *Route
	// Input is the request's input, which Laravel Cloud receives when it
	// captures request payloads.
	Input func() map[string]any
	// UserID is the logged-in user's ID, or "" for a guest.
	UserID string
}

// A Route is the route that matched a request.
type Route struct {
	Name    string
	Methods []string
	Domain  string
	Path    string
	Action  string
}

// Report sends the report, and reports whether Laravel Cloud received it
// instead of the logs.
func (r *Reporter) Report(ctx context.Context, report Report) bool {
	line, err := json.Marshal(r.payload(ctx, report))
	if err != nil {
		return false
	}

	return r.socket.Send(append(line, '\n')) == nil && r.config.Stop
}

func (r *Reporter) payload(ctx context.Context, report Report) map[string]any {
	logged, _, _ := values.Encode(ctx)
	if logged == nil {
		logged = jsontext.Value("{}")
	}
	traceID, executionType, execution := r.execution(ctx, report.Request)
	userID := any(nil)
	if id, ok := values.Hidden[string](ctx, UserID); ok {
		userID = id
	}
	if report.Request != nil && report.Request.UserID != "" {
		userID = report.Request.UserID
	}

	previous := []map[string]any{}
	for cause := errors.Unwrap(report.Err); cause != nil; cause = errors.Unwrap(cause) {
		previous = append(previous, map[string]any{"class": class(cause), "code": "0", "message": cause.Error(), "trace": []any{}})
	}

	id := ReportID(ctx)
	if id == "" {
		id = str.UUID7()
	}

	return map[string]any{
		"_cloud_event":      "exception",
		"id":                id,
		"timestamp":         timestamp(time.Now()),
		"exception_context": map[string]any{},
		"laravel_context":   logged,
		"trace_id":          traceID,
		"execution_type":    executionType,
		"execution_context": execution,
		"user_id":           userID,
		"handled":           report.Handled,
		"class":             class(report.Err),
		"code":              "0",
		"message":           report.Err.Error(),
		"trace":             r.trace(ctx, report),
		"previous":          previous,
	}
}

func (r *Reporter) execution(ctx context.Context, request *Request) (traceID any, executionType string, execution map[string]any) {
	if job := jobOf(ctx); job != nil {
		if id, ok := values.Hidden[string](ctx, TraceID); ok {
			traceID = id
		}

		return traceID, "job", map[string]any{
			"timestamp":  timestamp(job.StartedAt),
			"attempt":    job.Attempt,
			"attempt_id": job.AttemptID,
			"uuid":       job.UUID,
			"name":       job.Name,
			"connection": job.Connection,
			"queue":      job.Queue,
		}
	}
	if task := taskOf(ctx); task != nil {
		var repeat any
		if task.RepeatSeconds > 0 {
			repeat = task.RepeatSeconds
		}

		return r.commandTraceID, "scheduled_task", map[string]any{
			"timestamp":                timestamp(task.StartedAt),
			"name":                     task.Name,
			"class":                    nil,
			"cron":                     task.Cron,
			"timezone":                 task.Timezone,
			"repeat_seconds":           repeat,
			"without_overlapping":      task.WithoutOverlapping,
			"on_one_server":            task.OnOneServer,
			"run_in_background":        false,
			"even_in_maintenance_mode": false,
		}
	}
	if request != nil {
		if id := RequestID(ctx); id != "" {
			traceID = id
		}
		var route any
		if request.Route != nil {
			route = map[string]any{
				"name":    orNil(request.Route.Name),
				"methods": request.Route.Methods,
				"domain":  orNil(request.Route.Domain),
				"path":    request.Route.Path,
				"action":  request.Route.Action,
			}
		}
		var payload any
		if r.config.CaptureRequestPayload && request.Input != nil {
			payload = r.redactPayload(request.Input())
		}

		return traceID, "request", map[string]any{
			"timestamp": timestamp(request.ReceivedAt),
			"headers":   r.headers(request.Header),
			"method":    request.Method,
			"url":       request.URL,
			"ip":        request.IP,
			"route":     route,
			"payload":   payload,
			"files":     nil,
		}
	}

	command := commandOf(ctx)
	if command == nil {
		name := ""
		if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
			name = os.Args[1]
		}

		return r.commandTraceID, "command", map[string]any{"timestamp": nil, "name": name, "class": nil, "command": nil}
	}

	return r.commandTraceID, "command", map[string]any{
		"timestamp": timestamp(command.StartedAt),
		"name":      command.Name,
		"class":     nil,
		"command":   command.Line,
	}
}

// headers returns the request's headers, each name with its values in a
// list, with the configured headers redacted.
func (r *Reporter) headers(header http.Header) map[string][]string {
	redacted := make(map[string][]string, len(header))
	for name, values := range header {
		sensitive := slices.ContainsFunc(r.config.RedactHeaders, func(redact string) bool { return strings.EqualFold(redact, name) })
		lower := strings.ToLower(name)
		out := make([]string, len(values))
		for i, value := range values {
			switch {
			case !sensitive:
				out[i] = value
			case lower == "authorization" || lower == "proxy-authorization":
				out[i] = redactAuthorization(value)
			case lower == "cookie":
				out[i] = redactCookies(value)
			default:
				out[i] = redact(value)
			}
		}
		redacted[lower] = out
	}

	return redacted
}

// redactPayload returns the input with the configured fields redacted, at
// any depth.
func (r *Reporter) redactPayload(input map[string]any) map[string]any {
	redacted := make(map[string]any, len(input))
	for key, value := range input {
		switch value := value.(type) {
		case map[string]any:
			redacted[key] = r.redactPayload(value)
		case []any:
			items := make([]any, len(value))
			for i, item := range value {
				if object, ok := item.(map[string]any); ok {
					item = r.redactPayload(object)
				}
				items[i] = item
			}
			redacted[key] = items
		default:
			if slices.Contains(r.config.RedactRequestPayloadFields, key) {
				redacted[key] = redact(scalarText(value))
			} else {
				redacted[key] = value
			}
		}
	}

	return redacted
}

// An Option is a command option that was set on the command line.
type Option struct {
	Name  string
	Value string
	// Switch says the option is on or off, such as --force, rather than
	// taking a value.
	Switch bool
}

// CommandLine returns the command line that Laravel Cloud shows for a
// command: its name, the options that were set, and its arguments, with
// the configured options redacted.
func CommandLine(cfg *config.CloudExceptions, name string, options []Option, args []string) string {
	tokens := []string{name}
	for _, option := range options {
		switch {
		case option.Switch && option.Value == "true":
			tokens = append(tokens, "--"+option.Name)
		case slices.Contains(cfg.RedactCommandInputFields, option.Name):
			tokens = append(tokens, "--"+option.Name+"="+redact(option.Value))
		default:
			tokens = append(tokens, "--"+option.Name+"="+escapeToken(option.Value))
		}
	}
	for _, arg := range args {
		tokens = append(tokens, escapeToken(arg))
	}

	return strings.Join(tokens, " ")
}

// maxFrames is the most frames of a trace that Laravel Cloud receives.
const maxFrames = 64

// A frame is one call in a trace.
type frame struct {
	function, file string
	line           int
}

// trace returns the error's trace in Laravel Classic's frames: where the
// error happened, then each line further out with the function called
// there. The lines come from the stack of the panic, or of the call to Fail
// or of the handled report, starting at the first frame outside the
// framework and without the standard library's frames. An error that has
// none of these, such as one a job returned, starts at the function that
// the job, task, or command ran.
func (r *Reporter) trace(ctx context.Context, report Report) []map[string]any {
	var frames []frame
	switch {
	case report.Stack != nil:
		frames = stackFrames(report.Stack)
	case report.Callers != nil:
		callers := runtime.CallersFrames(report.Callers)
		for {
			f, more := callers.Next()
			frames = append(frames, frame{f.Function, f.File, f.Line})
			if !more {
				break
			}
		}
	}

	var sites []frame
	recording := true
	for _, f := range frames {
		pkg := packageOf(f.function)
		if isStandard(pkg, f.file) {
			continue
		}
		recording = recording && isFramework(pkg)
		if recording {
			continue
		}
		sites = append(sites, frame{f.function, r.relative(f.file), f.line})
		if len(sites) >= maxFrames {
			break
		}
	}
	if len(sites) == 0 {
		if fn := entryOf(ctx); fn != nil {
			file, line := fn.FileLine(fn.Entry())
			sites = append(sites, frame{fn.Name(), r.relative(file), line})
		}
	}

	return classicFrames(sites)
}

// classicFrames returns Laravel Classic's frames for a stack's lines, from
// the innermost out. A PHP frame names the function called at its line, so
// Laravel Cloud labels each line with the next frame's function, the one
// the line is in: the first frame has only where the error happened, each
// frame after it the function the line before it is in, and a last frame
// without a file the outermost line's function.
func classicFrames(sites []frame) []map[string]any {
	trace := make([]map[string]any, 0, len(sites)+1)
	called := ""
	for _, site := range sites {
		f := map[string]any{"file": site.file, "line": site.line}
		if called != "" {
			maps.Copy(f, callable(called))
		}
		trace = append(trace, f)
		called = site.function
	}
	if called != "" {
		trace = append(trace, callable(called))
	}

	return trace
}

// callable returns a frame's class, type, and function for a Go function's
// name: its package, or its package and receiver type for a method, and its
// name, such as github.com/laravel/go-framework/web.Kernel and serve for
// github.com/laravel/go-framework/web.(*Kernel).serve. A closure is known
// by the function it's in, and type parameters are left out.
func callable(function string) map[string]any {
	pkg := packageOf(function)
	name := strings.TrimSuffix(strings.TrimPrefix(function[len(pkg):], "."), "-fm")
	parts := strings.Split(strings.ReplaceAll(name, "[...]", ""), ".")
	for len(parts) > 1 && isClosure(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	class := pkg
	if len(parts) > 1 {
		class, parts = pkg+"."+strings.Trim(parts[0], "(*)"), parts[1:]
	}

	return map[string]any{"class": class, "type": ".", "function": strings.Join(parts, ".")}
}

// isClosure reports whether part of a function's name names a closure in
// it, such as func1, or a closure in that closure, such as 2.
func isClosure(part string) bool {
	digits := strings.TrimPrefix(part, "func")

	return strings.Trim(digits, "0123456789") == ""
}

// entryOf returns the function that the job, task, or command that ctx
// runs ran, or nil.
func entryOf(ctx context.Context) *runtime.Func {
	var entry any
	switch {
	case jobOf(ctx) != nil:
		entry = jobOf(ctx).Entry
	case taskOf(ctx) != nil:
		entry = taskOf(ctx).Entry
	case commandOf(ctx) != nil:
		entry = commandOf(ctx).Entry
	}
	if fn := reflect.ValueOf(entry); fn.Kind() == reflect.Func {
		return runtime.FuncForPC(fn.Pointer())
	}

	return nil
}

// relative returns file relative to the application's base path when it's
// inside it. A dependency's file is under vendor/, where Laravel Cloud
// collapses a trace's frames as it does a PHP application's Composer
// packages, at its module's path and version, such as
// vendor/github.com/laravel/go-framework@v0.1.0/web/web.go.
func (r *Reporter) relative(file string) string {
	if rel, err := filepath.Rel(r.basePath, file); err == nil && filepath.IsAbs(file) && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	slash := filepath.ToSlash(file)
	if _, module, ok := strings.Cut(slash, "/pkg/mod/"); ok {
		return "vendor/" + module
	}
	// A binary built with -trimpath names a file by its module's path, such
	// as app/routes/web.go for the application's own, with the version for a
	// dependency's...
	if !filepath.IsAbs(file) {
		if all := modules(); len(all) > 0 {
			if rel, ok := strings.CutPrefix(slash, all[0]+"/"); ok {
				return rel
			}
		}
		if strings.Contains(slash, "@") {
			return "vendor/" + slash
		}
	}

	return file
}

// stackFrames reads the frames of a goroutine's stack, as debug.Stack
// writes it: a function's line, such as main.boom(...), then a tab and its
// file and line, such as /app/main.go:9 +0x3f.
func stackFrames(stack []byte) []frame {
	var frames []frame
	lines := strings.Split(string(stack), "\n")
	for i := 1; i+1 < len(lines); i++ {
		function, location := lines[i], lines[i+1]
		if function == "" || strings.HasPrefix(function, "\t") || !strings.HasPrefix(location, "\t") {
			continue
		}
		function = strings.TrimPrefix(function, "created by ")
		function, _, _ = strings.Cut(function, " in goroutine ")
		if open := strings.LastIndexByte(function, '('); open > 0 && strings.HasSuffix(function, ")") {
			function = function[:open]
		}
		location, _, _ = strings.Cut(strings.TrimPrefix(location, "\t"), " +0x")
		if file, line, ok := splitLocation(location); ok {
			frames = append(frames, frame{function, file, line})
		}
		i++
	}

	return frames
}

// splitLocation splits a location, such as /app/main.go:9, into its file
// and line.
func splitLocation(location string) (file string, line int, ok bool) {
	colon := strings.LastIndexByte(location, ':')
	if colon < 0 {
		return "", 0, false
	}
	line, err := strconv.Atoi(location[colon+1:])

	return location[:colon], line, err == nil
}

// packageOf returns the import path of the package that defined function,
// such as net/http for net/http.(*conn).serve.
func packageOf(function string) string {
	slash := strings.LastIndexByte(function, '/')
	if dot := strings.IndexByte(function[slash+1:], '.'); dot >= 0 {
		return function[:slash+1+dot]
	}

	return function
}

// isFramework reports whether pkg is one of the framework's packages, whose
// frames come first in a trace: recovering the panic, or reporting the
// error.
func isFramework(pkg string) bool {
	return pkg == "github.com/laravel/go-framework" || strings.HasPrefix(pkg, "github.com/laravel/go-framework/")
}

// isStandard reports whether a frame of pkg, in file, is the standard
// library's, such as its panic machinery or its HTTP server: a package that
// no module of the binary holds. A binary built with -trimpath names the
// standard library's files as it names a module's, such as
// runtime/panic.go, so the file alone doesn't tell. Without the modules, a
// standard library file sits at src/<pkg> in the Go installation.
func isStandard(pkg, file string) bool {
	if pkg == "main" || strings.Contains(strings.SplitN(pkg, "/", 2)[0], ".") {
		return false
	}
	all := modules()
	if len(all) == 0 {
		return strings.Contains(filepath.ToSlash(file), "/src/"+pkg+"/")
	}

	return !slices.ContainsFunc(all, func(module string) bool {
		return pkg == module || strings.HasPrefix(pkg, module+"/")
	})
}

// modules returns the paths of the modules the binary was built from.
var modules = sync.OnceValue(func() []string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	paths := []string{info.Main.Path}
	for _, dep := range info.Deps {
		paths = append(paths, dep.Path)
	}

	return paths
})

// class returns the name of err's type, looking through the wrapping that
// fmt.Errorf adds, which every error would otherwise share.
func class(err error) string {
	for {
		name := fmt.Sprintf("%T", err)
		next := errors.Unwrap(err)
		if name != "*fmt.wrapError" || next == nil {
			return name
		}
		err = next
	}
}

// timestamp returns t as Laravel Cloud reads it, such as
// 2026-11-25 15:02:58.476885, in UTC.
func timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000000")
}

// orNil returns s, or nil for "", which Laravel Cloud reads as null.
func orNil(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func scalarText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case bool:
		if value {
			return "1"
		}

		return "0"
	}

	return fmt.Sprint(value)
}

// redact returns a value's length in place of the value, as Laravel Classic
// redacts it.
func redact(value string) string {
	if len(value) == 1 {
		return "[1 byte redacted]"
	}

	return fmt.Sprintf("[%d bytes redacted]", len(value))
}

// authorizationSchemes are the schemes that an Authorization header keeps
// when it's redacted.
var authorizationSchemes = []string{
	"basic", "bearer", "concealed", "digest", "dpop", "gnap", "hoba", "mutual",
	"negotiate", "oauth", "privatetoken", "scram-sha-1", "scram-sha-256", "vapid",
}

// redactAuthorization redacts an Authorization header's value after its
// scheme, when the scheme is a known one.
func redactAuthorization(value string) string {
	scheme, credentials, ok := strings.Cut(value, " ")
	if ok && slices.ContainsFunc(authorizationSchemes, func(known string) bool { return strings.EqualFold(known, scheme) }) {
		return scheme + " " + redact(credentials)
	}

	return redact(value)
}

// redactCookies redacts a Cookie header's values, and keeps the names of
// its cookies.
func redactCookies(value string) string {
	cookies := strings.Split(value, ";")
	for i, cookie := range cookies {
		name, val, ok := strings.Cut(cookie, "=")
		if !ok {
			return redact(value)
		}
		cookies[i] = strings.TrimSpace(name) + "=" + redact(val)
	}

	return strings.Join(cookies, "; ")
}

// escapeToken quotes a command line token for a shell, unless it's a plain
// word, as Symfony's console escapes it.
func escapeToken(token string) string {
	plain := token != "" && !strings.ContainsFunc(token, func(c rune) bool {
		return c != '_' && c != '-' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
	})
	if plain {
		return token
	}

	return "'" + strings.ReplaceAll(token, "'", `'\''`) + "'"
}
