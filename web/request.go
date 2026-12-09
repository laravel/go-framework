package web

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/internal/authguard"
	"go.laravel.com/session"
	"go.laravel.com/urls"
)

// Request represents an incoming HTTP request. It embeds [*http.Request],
// exposing standard fields and methods such as Method, URL, Header, Context,
// and PathValue, while adding input parsing, content negotiation, session
// access, authentication lookup, and URL helpers.
//
// Request also implements [context.Context] by delegating Deadline, Done, Err,
// and Value to r.Context(), so handlers can pass r directly to framework and
// database calls such as config.From(r) and slog.InfoContext(r, ...).
type Request struct {
	*http.Request

	state *state
}

// state is what one request carries through the pipeline. Copies of a
// Request share it, so a change in middleware reaches the handler.
//
// A handler under a deadline runs on a copy of the state, so one that
// outlives it can't change the request that answers. Only the mutable
// pipeline fields are committed back when the handler finishes in time;
// fixed metadata and synchronized handles stay untouched so concurrent
// error reporting never races with Within.
type state struct {
	kernel       *Kernel
	id           string
	ip           string
	secure       bool
	host         string
	root         string
	limits       *Limits
	plainCookies []string
	captured     *Captured
	cancel       context.CancelFunc
	cleanup      *cleanup

	pipeline
}

// pipeline holds the per-request state that handlers and middleware may
// mutate while serving a request.
type pipeline struct {
	route   Route
	input   input
	cookies []*http.Cookie
	session *session.Session
	view    *renderedView

	// bag is the error bag that the request's last ValidateIn chose.
	bag string
	// failure is the error that the request's response rendered, for the
	// request's span.
	failure error
}

// cleanup is what runs once the response has been sent. A handler that
// outlives its deadline may still add to it while the kernel runs it.
type cleanup struct {
	mu       sync.Mutex
	finished bool
	funcs    []func()
}

// finish runs the registered cleanup. Cleanup registered afterward runs at
// once.
//
// The server holds a short response back until the kernel returns, so finish
// flushes it first: the visitor doesn't wait for the cleanup.
func (st *state) finish(w http.ResponseWriter) {
	c := st.cleanup
	c.mu.Lock()
	funcs := c.funcs
	c.funcs, c.finished = nil, true
	c.mu.Unlock()

	if len(funcs) > 0 {
		http.NewResponseController(w).Flush()
	}

	for _, clean := range funcs {
		clean()
	}
}

// Route describes the matched route for an incoming [Request].
type Route struct {
	// Name is the route's registered name, such as "users.show", or "".
	Name string
	// URI is the route's registered path pattern, such as "/users/{user}".
	URI string
	// Domain is the route's registered host pattern, or "" if domainless.
	Domain string
	// Methods lists the HTTP methods the route handles, including HEAD for
	// GET routes. An empty slice matches all methods.
	Methods []string
	// Handler is the qualified name of the route's handler, such as
	// "app/handlers/users.Show".
	Handler string
	// Middleware lists the route's middleware names in execution order
	// (outermost first), excluding global middleware that runs before routing.
	Middleware []string
	// Standard reports whether the route is served by a standard
	// [http.Handler] mounted via Router.Handle. When true, [Request.ParseInput]
	// leaves the request body unread for the handler.
	Standard bool
	// Fields maps route parameter names to their explicit model binding
	// columns (for example, "{post:slug}" maps "post" to "slug").
	Fields map[string]string
	// JSON reports whether the route always renders errors as JSON regardless
	// of the Accept header.
	JSON bool
}

// NoLimit disables a limit in [Limits], such as for a route that streams its
// own request body.
const NoLimit = -1

// Limits configures maximum sizes and counts accepted in a request body. Pass
// [NoLimit] (or any negative value) to disable a limit.
type Limits struct {
	// Body is the maximum size in bytes for non-multipart request bodies and
	// for total text fields in multipart requests. For JSON bodies, Body also
	// caps the cumulative byte length of all keys and array indexes (each
	// counted with its enclosing keys) at ten times Body (20 MiB by default).
	Body int64
	// Uploads is the maximum total size in bytes for multipart request bodies,
	// including uploaded files.
	Uploads int64
	// Fields is the maximum number of fields allowed in a JSON body, form body,
	// or query string.
	Fields int
	// Files is the maximum number of uploaded files allowed in a multipart
	// request.
	Files int
}

// NewRequest wraps r in a [*Request] backed by a default [Kernel], useful when
// calling a [Handler] directly in unit tests. Requests served through an
// application are wrapped by its [Kernel] automatically.
func NewRequest(r *http.Request) *Request {
	req, _ := (&Kernel{}).request(r, nil)

	return req
}

// WithContext returns a shallow copy of r whose underlying [*http.Request]
// carries ctx while sharing the same request state.
func (r *Request) WithContext(ctx context.Context) *Request {
	return &Request{Request: r.Request.WithContext(ctx), state: r.state}
}

// WithHTTP returns a shallow copy of r wrapping request while sharing the same
// request state, such as after standard middleware modifies the [*http.Request].
func (r *Request) WithHTTP(request *http.Request) *Request {
	return &Request{Request: request, state: r.state}
}

// ID returns the request's unique ID, also sent in the [RequestIDHeader]
// response header and included on request log entries.
func (r *Request) ID() string {
	return r.state.id
}

// Deadline delegates to r.Context().Deadline().
func (r *Request) Deadline() (time.Time, bool) {
	return r.Context().Deadline()
}

// Done delegates to r.Context().Done().
func (r *Request) Done() <-chan struct{} {
	return r.Context().Done()
}

// Err delegates to r.Context().Err().
func (r *Request) Err() error {
	return r.Context().Err()
}

// Value delegates to r.Context().Value(key).
func (r *Request) Value(key any) any {
	return r.Context().Value(key)
}

// Route returns the matched [Route], or the zero [Route] in global middleware
// or when no route matched. When a path matches only API routes for other HTTP
// methods, Route has only JSON set to true.
func (r *Request) Route() Route {
	return r.state.route
}

// RouteField returns the model binding column declared after a colon in the
// matched route's parameter (such as "slug" for "/posts/{post:slug}"), or ""
// if none was specified.
func (r *Request) RouteField(param string) string {
	return r.state.route.Fields[param]
}

// SetRoute records the matched [Route] on r. The router calls SetRoute during
// dispatch.
func (r *Request) SetRoute(route Route) {
	r.state.route = route
}

// RouteIs reports whether the matched route's name matches any pattern in
// patterns, where "*" matches any sequence of characters (for example,
// r.RouteIs("admin.*")).
func (r *Request) RouteIs(patterns ...string) bool {
	return r.state.route.Name != "" && matchesAny(patterns, r.state.route.Name)
}

// Is reports whether the request path matches any pattern in patterns, where
// "*" matches any sequence of characters including slashes (for example,
// r.Is("admin/*")).
func (r *Request) Is(patterns ...string) bool {
	return matchesAny(patterns, strings.Trim(r.URL.Path, "/"))
}

func matchesAny(patterns []string, text string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		return match(strings.Trim(pattern, "/"), text)
	})
}

// match reports whether text matches pattern, where each * in pattern stands
// for any text, slashes included.
//
// Each piece between two stars matches where it first appears, which leaves
// the most text for the pieces after it, so no choice is ever revisited.
func match(pattern, text string) bool {
	prefix, rest, wild := strings.Cut(pattern, "*")
	if !wild {
		return pattern == text
	}
	if !strings.HasPrefix(text, prefix) {
		return false
	}

	text = text[len(prefix):]
	for {
		piece, after, more := strings.Cut(rest, "*")
		if !more {
			return strings.HasSuffix(text, piece)
		}

		at := strings.Index(text, piece)
		if at < 0 {
			return false
		}
		text, rest = text[at+len(piece):], after
	}
}

// PathInt parses the route path parameter named name as an int64. If the value
// is not a valid integer, it returns a 404 [*Error] suitable for passing
// directly to [Fail].
func (r *Request) PathInt(name string) (int64, error) {
	value, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil {
		return 0, &Error{Status: http.StatusNotFound}
	}

	return value, nil
}

// IsSecure reports whether the request arrived over HTTPS, either directly or
// via a trusted proxy's X-Forwarded-Proto header.
func (r *Request) IsSecure() bool {
	return r.state.secure
}

// IP returns the client's IP address, respecting X-Forwarded-For when the
// request comes through a trusted proxy.
func (r *Request) IP() string {
	return r.state.ip
}

// Hostname returns the request host without its port, such as "example.com".
func (r *Request) Hostname() string {
	return hostname(r.Host)
}

// hostname returns host, as in a Host header or a URL's authority, without
// its port, such as "example.com" for "example.com:8000". A host that doesn't
// parse is returned as it is.
func hostname(host string) string {
	// A name or IPv4 address with an optional port needs no parsing, which
	// covers nearly every request.
	name, port, _ := strings.Cut(host, ":")
	if plainHost(name) && strings.Trim(port, "0123456789") == "" {
		return name
	}
	if u, err := url.Parse("//" + host); err == nil {
		return u.Hostname()
	}

	return host
}

// plainHost reports whether host holds only letters, digits, dots, and
// hyphens, which url.Parse accepts as they are.
func plainHost(host string) bool {
	for i := range len(host) {
		if c := host[i]; !isAlphanumeric(c) && c != '.' && c != '-' {
			return false
		}
	}

	return true
}

// Root returns the request's scheme and host, such as "https://example.com".
func (r *Request) Root() string {
	if r.Host == r.state.host && r.state.root != "" {
		return r.state.root
	}

	return scheme(r.IsSecure()) + "://" + r.Host
}

// scheme returns https for a request that arrived over HTTPS, and http
// otherwise.
func scheme(secure bool) string {
	if secure {
		return "https"
	}

	return "http"
}

// FullURL returns the full request URL including its scheme, host, path, and
// query string.
func (r *Request) FullURL() string {
	return r.withQuery(r.URL.RawQuery)
}

// FullURLWithQuery returns the full request URL with values merged into its
// query string. Setting a key such as "tags" also replaces any existing
// bracketed keys like "tags[]" or "tags[0]".
func (r *Request) FullURLWithQuery(values url.Values) string {
	query := withoutParams(r.URL.Query(), slices.Collect(maps.Keys(values)))
	maps.Copy(query, values)

	return r.withQuery(query.Encode())
}

// FullURLWithoutQuery returns the full request URL with each parameter in keys
// removed, including bracketed forms such as "tags[]" and "tags[0]".
func (r *Request) FullURLWithoutQuery(keys ...string) string {
	return r.withQuery(withoutParams(r.URL.Query(), keys).Encode())
}

// withoutParams removes the parameters named names from query, including
// the bracketed fields of each, such as tags[] for tags.
func withoutParams(query url.Values, names []string) url.Values {
	maps.DeleteFunc(query, func(key string, _ []string) bool {
		return slices.ContainsFunc(names, func(name string) bool {
			return key == name || strings.HasPrefix(key, name+"[")
		})
	})

	return query
}

func (r *Request) withQuery(query string) string {
	link := r.Root() + r.URL.EscapedPath()
	if query != "" {
		link += "?" + query
	}

	return link
}

// BearerToken extracts the bearer token from the Authorization header, or
// returns "" if the header is missing or uses another scheme.
func (r *Request) BearerToken() string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}

	return strings.TrimSpace(token)
}

// IsJSON reports whether the request Content-Type is JSON (application/json or
// any +json media type).
func (r *Request) IsJSON() bool {
	return isJSON(r.Header.Get("Content-Type"))
}

func isJSON(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)

	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// IsAJAX reports whether the request carries the X-Requested-With:
// XMLHttpRequest header.
func (r *Request) IsAJAX() bool {
	return r.Header.Get("X-Requested-With") == "XMLHttpRequest"
}

// IsPrefetch reports whether the request is a browser prefetch (via X-Moz,
// Purpose, or Sec-Purpose headers). Chrome sends a prerender as
// Sec-Purpose: prefetch;prerender.
func (r *Request) IsPrefetch() bool {
	purpose, _, _ := strings.Cut(r.Header.Get("Sec-Purpose"), ";")

	return strings.EqualFold(r.Header.Get("X-Moz"), "prefetch") ||
		strings.EqualFold(r.Header.Get("Purpose"), "prefetch") ||
		strings.EqualFold(strings.TrimSpace(purpose), "prefetch")
}

// ExpectsJSON reports whether the client expects a JSON response: the matched
// route forces JSON, [Request.WantsJSON] is true, or the request is an AJAX
// request that accepts any content type.
func (r *Request) ExpectsJSON() bool {
	return r.state.route.JSON || r.WantsJSON() || r.IsAJAX() && r.acceptsAnything()
}

// WantsJSON reports whether JSON is the highest-priority media type in the
// request's Accept header.
func (r *Request) WantsJSON() bool {
	return isJSON(topSpec(r.acceptSpecs()).mediaType)
}

// Accepts reports whether the request's Accept header permits any of
// contentTypes. Requests without an Accept header accept all content types.
// A media range with a zero quality value, such as "application/json;q=0",
// rejects the media types it matches, and a more specific range overrides a
// wildcard.
func (r *Request) Accepts(contentTypes ...string) bool {
	specs := r.acceptSpecs()
	if len(specs) == 0 {
		return true
	}

	return slices.ContainsFunc(contentTypes, func(contentType string) bool {
		quality, _, matched := specificMatch(specs, contentType, false)

		return matched && quality > 0
	})
}

// Prefers returns the most preferred media type from contentTypes according to
// the request's Accept header, or "" if none match. A request with no Accept
// header returns contentTypes[0].
func (r *Request) Prefers(contentTypes ...string) string {
	specs := r.acceptSpecs()
	if len(specs) == 0 {
		return contentTypes[0]
	}

	preferred, at := "", len(specs)
	quality := 0.0
	for _, contentType := range contentTypes {
		matchedQuality, matchedAt, matched := acceptMatch(specs, contentType)
		if !matched || matchedQuality <= 0 {
			continue
		}
		if matchedQuality > quality || (matchedQuality == quality && matchedAt < at) {
			preferred, quality, at = contentType, matchedQuality, matchedAt
		}
	}

	return preferred
}

func (r *Request) acceptsAnything() bool {
	specs := r.acceptSpecs()
	if len(specs) == 0 {
		return true
	}

	top := topSpec(specs).mediaType
	if top != "*/*" && top != "*" {
		return false
	}

	// A more specific range may still exclude JSON.
	quality, _, matched := specificMatch(specs, "application/json", false)

	return !matched || quality > 0
}

// acceptSpec is one media range from an Accept header with its quality value.
type acceptSpec struct {
	mediaType string
	quality   float64
}

// acceptSpecs returns the media ranges in the Accept header, most preferred
// first. Ranges with a zero quality are kept, so a client can reject a media
// type, and a more specific range sorts before a wildcard of equal quality.
func (r *Request) acceptSpecs() []acceptSpec {
	var specs []acceptSpec

	for _, value := range r.Header.Values("Accept") {
		for entry := range strings.SplitSeq(value, ",") {
			mediaType, params, err := mime.ParseMediaType(entry)
			if err != nil {
				continue
			}
			quality := 1.0
			if q, err := strconv.ParseFloat(params["q"], 64); err == nil {
				quality = q
			}
			specs = append(specs, acceptSpec{mediaType, quality})
		}
	}

	slices.SortStableFunc(specs, func(a, b acceptSpec) int {
		return cmp.Or(cmp.Compare(b.quality, a.quality), cmp.Compare(acceptSpecificity(b.mediaType), acceptSpecificity(a.mediaType)))
	})

	return specs
}

// topSpec returns the first spec whose quality is above zero, or the zero spec
// when every range was rejected.
func topSpec(specs []acceptSpec) acceptSpec {
	for _, spec := range specs {
		if spec.quality > 0 {
			return spec
		}
	}

	return acceptSpec{}
}

// acceptSpecificity reports how specific a media range is, where an exact type
// beats a type wildcard, which beats "*/*".
func acceptSpecificity(mediaType string) int {
	if mediaType == "*" || mediaType == "*/*" {
		return 0
	}
	if _, subtype, _ := strings.Cut(mediaType, "/"); subtype == "*" {
		return 1
	}

	return 2
}

// specificMatch returns the quality and the position in specs of the most
// specific range whose media type matches contentType, either directly or, when
// compatible is true, as the candidate's suffix, such as "json" for
// "application/vnd.api+json".
func specificMatch(specs []acceptSpec, contentType string, compatible bool) (float64, int, bool) {
	at, quality, specificity := -1, 0.0, -1
	for i, spec := range specs {
		matches := acceptMatches(spec.mediaType, contentType)
		if compatible && !matches {
			matches = acceptMatches(contentType, spec.mediaType)
		}
		if !matches {
			continue
		}
		s := acceptSpecificity(spec.mediaType)
		if s > specificity || (s == specificity && spec.quality > quality) {
			at, quality, specificity = i, spec.quality, s
		}
	}

	return quality, at, at >= 0
}

// acceptMatch returns the quality and the position in specs of the most
// specific range that matches contentType. It falls back to a compatible
// media type, such as "application/json" for "application/vnd.api+json", only
// when no range matches directly.
func acceptMatch(specs []acceptSpec, contentType string) (float64, int, bool) {
	if quality, at, matched := specificMatch(specs, contentType, false); matched {
		return quality, at, true
	}

	return specificMatch(specs, contentType, true)
}

func acceptMatches(accept, contentType string) bool {
	if accept == "*/*" || accept == "*" || accept == contentType {
		return true
	}

	acceptType, acceptSubtype, _ := strings.Cut(accept, "/")
	contentMain, contentSubtype, _ := strings.Cut(contentType, "/")
	if acceptType != contentMain {
		return false
	}

	// application/json accepts application/problem+json.
	return acceptSubtype == "*" || strings.HasSuffix(contentSubtype, "+"+acceptSubtype)
}

// Session returns the visitor's [*session.Session]. It panics if the
// [go.laravel.com/middleware.StartSession] middleware (included in the web
// group) did not run on this route.
func (r *Request) Session() *session.Session {
	if r.state.session == nil {
		panic(fmt.Sprintf("web: %s %s has no session: add the StartSession middleware to its route", r.Method, r.URL.Path))
	}

	return r.state.session
}

// User returns the authenticated user as *U, or nil for a guest:
//
//	user := r.User[models.User]()
//
// Because auth.Session loads the user before the handler runs, repeated calls
// return the same user without additional queries. User panics if neither
// auth.Session nor auth.Via ran on the route, or if the route authenticates a
// different user type.
func (r *Request) User[U any]() *U {
	g := authguard.Find(r.Context())
	if g == nil {
		panic(fmt.Sprintf("web: %s %s has no authentication for %s: append auth.Session[%[3]s]{} to the web middleware group, after StartSession, or protect the route with auth.Via", r.Method, r.URL.Path, reflect.TypeFor[U]()))
	}
	logged := g.User()
	user, ok := logged.(*U)
	if !ok {
		panic(fmt.Sprintf("web: %s %s logs in %s, not %s", r.Method, r.URL.Path, reflect.TypeOf(logged).Elem(), reflect.TypeFor[U]()))
	}

	return user
}

// HasSession reports whether a [session.Session] is attached to r.
func (r *Request) HasSession() bool {
	return r.state.session != nil
}

// SetSession attaches s to r. [go.laravel.com/middleware.StartSession] calls
// SetSession when loading the session.
func (r *Request) SetSession(s *session.Session) {
	r.state.session = s
}

// Cookie returns the incoming cookie named name, or [http.ErrNoCookie]. Values
// are percent-unescaped, and routes running
// [go.laravel.com/middleware.EncryptCookies] decrypt them automatically.
func (r *Request) Cookie(name string) (*http.Cookie, error) {
	for _, c := range r.Cookies() {
		if c.Name == name {
			return c, nil
		}
	}

	return nil, http.ErrNoCookie
}

// CookieValue returns the decoded value of the incoming cookie named name, or
// "" if the cookie is not present:
//
//	theme := cmp.Or(r.CookieValue("theme"), "light")
func (r *Request) CookieValue(name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}

	return c.Value
}

// Cookies returns all incoming cookies with values decoded as described by
// [Request.Cookie].
func (r *Request) Cookies() []*http.Cookie {
	return r.state.cookies
}

// SetCookies replaces the incoming cookie list on r.
// [go.laravel.com/middleware.EncryptCookies] calls SetCookies with decrypted
// cookies.
func (r *Request) SetCookies(cookies []*http.Cookie) {
	r.state.cookies = slices.Clip(cookies)
}

// SentPlainCookie reports whether a test client sent the cookie named name as
// unencrypted plain text so [go.laravel.com/middleware.EncryptCookies] leaves
// it untouched. It always returns false outside tests.
func (r *Request) SentPlainCookie(name string) bool {
	return slices.Contains(r.state.plainCookies, name)
}

// finishCookie returns the cookie as it is sent: with the session cookie's
// attributes where it has none of its own, and its value percent-encoded.
func (r *Request) finishCookie(c *http.Cookie) *http.Cookie {
	session := config.From(r).Session
	sent := *c
	sent.Value = cookie.Escape(c.Value)
	if sent.Path == "" {
		sent.Path = session.Path
	}
	if sent.Domain == "" {
		sent.Domain = session.Domain
	}
	if sent.SameSite == 0 {
		sent.SameSite = session.SameSite
	}
	switch session.Secure {
	case config.SecureAlways:
		sent.Secure = true
	case config.SecureAuto:
		sent.Secure = sent.Secure || r.IsSecure()
	}

	return &sent
}

// browserCookieLimit is the largest cookie browsers keep, in bytes.
const browserCookieLimit = 4096

// ensureBrowsersKeep fails when a cookie is too large for a browser to keep,
// which would silently lose it, such as a session the cookie driver keeps.
// In production the failure is only reported, so one large cookie doesn't
// take a page down.
func (r *Request) ensureBrowsersKeep(cookies []*http.Cookie) error {
	for _, c := range cookies {
		// Escaping at most triples a value, so most cookies fit without
		// escaping them here as well as when they're sent.
		if len(c.Name)+len("=")+3*len(c.Value) <= browserCookieLimit {
			continue
		}
		size := len(c.Name) + len("=") + len(cookie.Escape(c.Value))
		if size <= browserCookieLimit {
			continue
		}

		err := fmt.Errorf(
			"web: the %s cookie is %d bytes, and browsers ignore cookies over %d bytes, so they won't keep it: store less in it, or, for the session cookie, choose another session driver",
			c.Name, size, browserCookieLimit)
		if cfg := config.From(r); cfg.App.Debug || cfg.App.Env == config.Testing {
			return err
		}
		r.Report(err)
	}

	return nil
}

// HasValidSignature reports whether r.URL carries a valid, unexpired signature
// verified by [urls.Verify].
func (r *Request) HasValidSignature() bool {
	return urls.Verify(r, r.URL) == nil
}

// Limits returns the active body [Limits] for r.
func (r *Request) Limits() Limits {
	return *r.state.limits
}

// SetLimits updates the body [Limits] for r. It has no effect if the request
// body has already been read.
func (r *Request) SetLimits(limits Limits) {
	*r.state.limits = limits
}

// OnFinish registers a cleanup callback to run after the HTTP response is
// flushed to the client. Callbacks run in registration order regardless of
// whether the request succeeded or failed, and are excluded from the logged
// request duration. The request context is canceled before callbacks run, and
// a callback registered after the response has already finished runs
// immediately.
func (r *Request) OnFinish(clean func()) {
	c := r.state.cleanup
	c.mu.Lock()
	finished := c.finished
	if !finished {
		c.funcs = append(c.funcs, clean)
	}
	c.mu.Unlock()

	if finished {
		clean()
	}
}
