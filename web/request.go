package web

import (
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

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/cookie"
	"github.com/laravel/go-framework/internal/authguard"
	"github.com/laravel/go-framework/session"
	"github.com/laravel/go-framework/urls"
)

// A Request is an HTTP request. It embeds the standard *http.Request, so
// r.Context(), r.Method, r.URL, r.Header, and r.PathValue are the standard
// ones. The methods here add what the standard request lacks: input from the
// query and body, content negotiation, the session, and URL generation.
//
// A Request is also the request's [context.Context], whose Deadline, Done,
// Err, and Value are those of r.Context(), so a handler passes r to the code
// it calls, as in config.From(r) and slog.InfoContext(r, ...).
type Request struct {
	*http.Request

	state *state
}

// state is what one request carries through the pipeline. Copies of a
// Request share it, so a change in middleware reaches the handler.
//
// A handler under a deadline runs on a copy of the state, so one that
// outlives it can't change the request that answers. The copy shares the
// limits, which the body reads, and the cleanup, which still runs.
type state struct {
	kernel       *Kernel
	received     time.Time
	id           string
	ip           string
	secure       bool
	route        Route
	limits       *Limits
	input        input
	cookies      []*http.Cookie
	plainCookies []string
	session      *session.Session
	view         *renderedView
	captured     *Captured
	cancel       context.CancelFunc
	cleanup      *cleanup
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

// A Route describes the route that matched a request.
type Route struct {
	// Name is the route's name, such as users.show, or "".
	Name string
	// URI is the route's path as registered, such as /users/{user}.
	URI string
	// Domain is the route's host as registered, or "".
	Domain string
	// Methods are the methods the route answers, with HEAD for a GET
	// route. None means all of them.
	Methods []string
	// Handler is the name of the route's handler, such as
	// app/handlers/users.Show.
	Handler string
	// Middleware names the middleware the route runs, outermost first,
	// such as github.com/laravel/go-framework/middleware.ValidateCSRFToken. Global
	// middleware runs before routing, so it isn't listed.
	Middleware []string
	// Standard reports whether a standard [http.Handler] answers the route,
	// as one the router's Handle mounts. The handler reads the body
	// itself, so [Request.ParseInput] leaves it unread.
	Standard bool
	// Fields names the field each parameter finds its model by, as the
	// route's path writes it after a colon: {post:slug} maps post to slug.
	// A parameter without one isn't listed.
	Fields map[string]string
	// JSON reports whether the route answers errors as JSON whatever the
	// request accepts, as API routes do.
	JSON bool
}

// Limits bound what a request may send. A limit below zero means no limit.
type Limits struct {
	// Body is the most bytes a request body may hold.
	Body int64
	// Uploads is the most bytes a multipart body may hold, files included.
	Uploads int64
	// Fields is the most fields a body may hold.
	Fields int
	// Files is the most files a body may hold.
	Files int
}

// NewRequest wraps a standard request for a handler you call yourself, as in
// a unit test. It uses the default configuration. Requests that arrive
// through the application are wrapped by the kernel.
func NewRequest(r *http.Request) *Request {
	return (&Kernel{}).request(r)
}

// WithContext returns a copy of r that carries ctx.
func (r *Request) WithContext(ctx context.Context) *Request {
	return &Request{Request: r.Request.WithContext(ctx), state: r.state}
}

// WithHTTP returns a copy of r that wraps another standard request, such as
// one a standard middleware changed.
func (r *Request) WithHTTP(request *http.Request) *Request {
	return &Request{Request: request, state: r.state}
}

// ID returns the request's ID, which is also in the X-Request-Id response
// header and on every log line the request writes.
func (r *Request) ID() string {
	return r.state.id
}

// Deadline returns the request context's deadline.
func (r *Request) Deadline() (time.Time, bool) {
	return r.Context().Deadline()
}

// Done returns a channel that's closed when the request's context ends.
func (r *Request) Done() <-chan struct{} {
	return r.Context().Done()
}

// Err returns why the request's context ended, or nil.
func (r *Request) Err() error {
	return r.Context().Err()
}

// Value returns the request context's value for key.
func (r *Request) Value(key any) any {
	return r.Context().Value(key)
}

// Route returns the route that matched, or a zero Route in global middleware
// and when none matched. A path that only API routes answer, with another
// method, has a Route with only JSON set.
func (r *Request) Route() Route {
	return r.state.route
}

// RouteField returns the field named after a colon in the matched route's
// parameter, such as "slug" for /posts/{post:slug}, or "" when the parameter
// names none.
func (r *Request) RouteField(param string) string {
	return r.state.route.Fields[param]
}

// SetRoute records the route that matched. The router calls it.
func (r *Request) SetRoute(route Route) {
	r.state.route = route
}

// RouteIs reports whether the matched route's name matches one of the
// patterns, where * stands for any text: r.RouteIs("admin.*").
func (r *Request) RouteIs(patterns ...string) bool {
	return r.state.route.Name != "" && matchesAny(patterns, r.state.route.Name)
}

// Is reports whether the request's path matches one of the patterns, where *
// stands for any text: r.Is("admin/*").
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

// PathInt returns the path parameter with the given name as an integer. A
// value that isn't an integer is a 404, so pass the error to [Fail] as it is.
func (r *Request) PathInt(name string) (int, error) {
	value, err := strconv.Atoi(r.PathValue(name))
	if err != nil {
		return 0, &Error{Status: http.StatusNotFound}
	}

	return value, nil
}

// IsSecure reports whether the request arrived over HTTPS, either directly
// or through a trusted proxy.
func (r *Request) IsSecure() bool {
	return r.state.secure
}

// IP returns the visitor's address. Behind a trusted proxy, it is the
// address the proxy reports.
func (r *Request) IP() string {
	return r.state.ip
}

// Hostname returns the request's host without its port, such as example.com.
func (r *Request) Hostname() string {
	if u, err := url.Parse("//" + r.Host); err == nil {
		return u.Hostname()
	}

	return r.Host
}

// Root returns the scheme and host of the request, such as
// https://example.com.
func (r *Request) Root() string {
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

// FullURL returns the request's URL with its query string.
func (r *Request) FullURL() string {
	return r.withQuery(r.URL.RawQuery)
}

// FullURLWithQuery returns the request's URL with the given values set in
// its query string. Setting tags also replaces tags[] and tags[0].
func (r *Request) FullURLWithQuery(values url.Values) string {
	query := withoutParams(r.URL.Query(), slices.Collect(maps.Keys(values)))
	maps.Copy(query, values)

	return r.withQuery(query.Encode())
}

// FullURLWithoutQuery returns the request's URL without the given query
// parameters. Removing tags also removes tags[] and tags[0].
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

// BearerToken returns the token in the Authorization header, or "".
func (r *Request) BearerToken() string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}

	return strings.TrimSpace(token)
}

// IsJSON reports whether the request's body is JSON.
func (r *Request) IsJSON() bool {
	return isJSON(r.Header.Get("Content-Type"))
}

func isJSON(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)

	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// IsAJAX reports whether a script made the request with XMLHttpRequest.
func (r *Request) IsAJAX() bool {
	return r.Header.Get("X-Requested-With") == "XMLHttpRequest"
}

// IsPrefetch reports whether the browser is loading the page ahead of a
// visit.
func (r *Request) IsPrefetch() bool {
	return strings.EqualFold(r.Header.Get("X-Moz"), "prefetch") ||
		strings.EqualFold(r.Header.Get("Purpose"), "prefetch") ||
		strings.EqualFold(r.Header.Get("Sec-Purpose"), "prefetch")
}

// ExpectsJSON reports whether the response should be JSON: the route is an
// API route, the request asks for JSON, or a script made it and accepts
// anything.
func (r *Request) ExpectsJSON() bool {
	return r.state.route.JSON || r.WantsJSON() || r.IsAJAX() && r.acceptsAnything()
}

// WantsJSON reports whether JSON is the response type the request prefers.
func (r *Request) WantsJSON() bool {
	accepted := r.accepted()

	return len(accepted) > 0 && isJSON(accepted[0])
}

// Accepts reports whether the request accepts one of the content types. A
// request without an Accept header accepts anything.
func (r *Request) Accepts(contentTypes ...string) bool {
	accepted := r.accepted()

	return len(accepted) == 0 || slices.ContainsFunc(accepted, func(accept string) bool {
		return slices.ContainsFunc(contentTypes, func(contentType string) bool {
			return acceptMatches(accept, contentType)
		})
	})
}

// Prefers returns the content type the request likes most among the given,
// or "" when it accepts none of them. A request that asks for a more
// specific type of one, such as application/vnd.api+json for
// application/json, prefers it. A request without an Accept header prefers
// the first.
func (r *Request) Prefers(contentTypes ...string) string {
	accepted := r.accepted()
	if len(accepted) == 0 {
		return contentTypes[0]
	}

	for _, accept := range accepted {
		for _, contentType := range contentTypes {
			if acceptMatches(accept, contentType) || acceptMatches(contentType, accept) {
				return contentType
			}
		}
	}

	return ""
}

func (r *Request) acceptsAnything() bool {
	accepted := r.accepted()

	return len(accepted) == 0 || accepted[0] == "*/*" || accepted[0] == "*"
}

// accepted returns the media types in the Accept header, most preferred
// first.
func (r *Request) accepted() []string {
	type preference struct {
		mediaType string
		quality   float64
	}
	var preferences []preference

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
			if quality > 0 {
				preferences = append(preferences, preference{mediaType, quality})
			}
		}
	}

	slices.SortStableFunc(preferences, func(a, b preference) int {
		return int(b.quality*1000) - int(a.quality*1000)
	})

	accepted := make([]string, len(preferences))
	for i, preference := range preferences {
		accepted[i] = preference.mediaType
	}

	return accepted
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

// Session returns the visitor's session. It panics when the route doesn't
// run the StartSession middleware, which the web middleware group includes.
func (r *Request) Session() *session.Session {
	if r.state.session == nil {
		panic(fmt.Sprintf("web: %s %s has no session: add the StartSession middleware to its route", r.Method, r.URL.Path))
	}

	return r.state.session
}

// User returns the logged-in user, or nil for a guest. Name your user type
// in brackets:
//
//	user := r.User[models.User]()
//
// The auth.Session middleware loads the user before the handler runs, so
// every call returns a copy of the same user. User panics when neither
// auth.Session nor auth.Via runs on the route, or when the route logs in
// users of another type.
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

// HasSession reports whether the request has a session.
func (r *Request) HasSession() bool {
	return r.state.session != nil
}

// SetSession gives the request its session. StartSession calls it.
func (r *Request) SetSession(s *session.Session) {
	r.state.session = s
}

// Cookie returns the cookie with the given name, or [http.ErrNoCookie].
// Its value is the one the application set: percent-encoding is undone,
// and on a route that runs the EncryptCookies middleware it is decrypted.
func (r *Request) Cookie(name string) (*http.Cookie, error) {
	for _, c := range r.Cookies() {
		if c.Name == name {
			return c, nil
		}
	}

	return nil, http.ErrNoCookie
}

// Cookies returns the cookies the browser sent, with their values as
// [Request.Cookie] describes.
func (r *Request) Cookies() []*http.Cookie {
	return r.state.cookies
}

// SetCookies replaces the cookies the request reports. EncryptCookies calls
// it with the decrypted cookies.
func (r *Request) SetCookies(cookies []*http.Cookie) {
	r.state.cookies = slices.Clip(cookies)
}

// SentPlainCookie reports whether a test client sent the cookie called name
// as plain text, so EncryptCookies should pass it on as it is. It is always
// false outside a test.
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

// HasValidSignature reports whether the request's URL carries a signature
// that matches it and hasn't expired.
func (r *Request) HasValidSignature() bool {
	return urls.Verify(r, r.URL) == nil
}

// Limits returns the limits on what the request may send.
func (r *Request) Limits() Limits {
	return *r.state.limits
}

// SetLimits changes the limits on what the request may send. It has no
// effect on a body that has already been read.
func (r *Request) SetLimits(limits Limits) {
	*r.state.limits = limits
}

// OnFinish registers a function to run once the response has been sent.
// The functions run in the order they were registered, whether the request
// succeeded or failed, and their time doesn't count toward the duration in
// the request's log line. The request's context has ended by the time they
// run, and the connection stays busy until they return. A function
// registered after the response was sent runs at once.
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
