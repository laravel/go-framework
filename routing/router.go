// Package routing maps requests to handlers by method, host, and path.
//
// A routes function registers the application's routes on a [Router]:
//
//	func Web(route *routing.Router, cfg *config.Config) {
//		route.Get("/", home.Show).Name("home")
//		route.Get("/users/{user}", users.Show).Name("users.show")
//
//		admin := route.Prefix("/admin").Middleware(auth.Authenticate{})
//		admin.Get("/", dashboard.Show)
//	}
//
// Paths use the standard library's pattern syntax: {user} matches one
// segment and {path...} matches the rest of the path. A trailing {page?} may
// be left out. Handlers read parameters with the request's PathValue method.
//
// Matching is done by [http.ServeMux], so the most specific route wins
// whatever the order of registration, and two routes that could answer the
// same request are an error when the application starts.
//
// A parameter fills a whole segment and its name holds letters, digits, and
// underscores. A {path...} parameter's value is decoded, so %2e%2e reaches
// the handler as "..": open files it names with [os.OpenInRoot].
//
// A path that has routes, but none for the request's method, answers with a
// 405 and an Allow header that lists the methods that work. An OPTIONS
// request to it gets the same header with a 200, unless an OPTIONS route
// answers it.
package routing

import (
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.laravel.com/head"
	"go.laravel.com/inertia"
	"go.laravel.com/internal/symbol"
	"go.laravel.com/web"
)

// A Router registers routes. [Router.Prefix], [Router.Name],
// [Router.Domain], [Router.Middleware], and [Router.Without] each return a
// router that registers into the same table with one more setting, so a
// group of routes is a variable:
//
//	api := route.Prefix("/api").Middleware(throttle)
//	api.Get("/users", users.Index)
type Router struct {
	table *table
	scope scope
}

// table is the routes every router derived from one [New] shares.
type table struct {
	routes    []*Route
	fallbacks []*Route
	static    string
	assets    assets
	names     map[string]*Route
}

// scope is what a router adds to the routes registered through it.
type scope struct {
	prefix     string
	names      string
	domain     string
	middleware []web.Middleware
	without    []web.Middleware
	json       bool
	heads      []head.Head
	limits     web.Limits
	timeout    time.Duration
	wheres     map[string]Constraint
}

// New returns a router with no routes.
func New() *Router {
	return &Router{table: &table{}}
}

// Get registers a route for GET requests. It also answers HEAD.
func (rt *Router) Get(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodGet}, uri, handler)
}

// Post registers a route for POST requests.
func (rt *Router) Post(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodPost}, uri, handler)
}

// Put registers a route for PUT requests.
func (rt *Router) Put(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodPut}, uri, handler)
}

// Patch registers a route for PATCH requests.
func (rt *Router) Patch(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodPatch}, uri, handler)
}

// Delete registers a route for DELETE requests.
func (rt *Router) Delete(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodDelete}, uri, handler)
}

// Options registers a route for OPTIONS requests.
func (rt *Router) Options(uri string, handler web.Handler) *Route {
	return rt.Match([]string{http.MethodOptions}, uri, handler)
}

// Any registers a route for every method.
func (rt *Router) Any(uri string, handler web.Handler) *Route {
	return rt.Match(nil, uri, handler)
}

// Match registers a route for the given methods, in any case.
func (rt *Router) Match(methods []string, uri string, handler web.Handler) *Route {
	methods = slices.Clone(methods)
	for i, method := range methods {
		methods[i] = strings.ToUpper(method)
	}

	route := rt.route(methods, uri, handler)
	route.action = functionName(handler)
	rt.table.routes = append(rt.table.routes, route)

	return route
}

// Handle registers a standard handler, such as a metrics endpoint or a file
// server, for every method. A pattern that starts with a method, as an
// [http.ServeMux] pattern may, registers it for that method alone:
//
//	route.Handle("POST /webhooks/stripe", webhook)
//
// The handler writes straight to the connection and reads the request's
// body itself.
func (rt *Router) Handle(pattern string, handler http.Handler) *Route {
	var methods []string
	if method, uri, ok := strings.Cut(pattern, " "); ok {
		methods, pattern = []string{method}, strings.TrimSpace(uri)
	}

	route := rt.Match(methods, pattern, web.WrapHandler(handler))
	route.action = fmt.Sprintf("%T", handler)
	route.raw = true

	return route
}

// Redirect registers a route that redirects to another URI with a 302. The
// destination may use the route's parameters:
//
//	route.Redirect("/blog/{slug...}", "https://blog.example.com/{slug...}")
//
// An optional parameter that the request leaves out drops its segment with
// its slash, so /archive/{page?} to /posts/{page?} sends /archive to /posts.
func (rt *Router) Redirect(from, to string) *Route {
	return rt.redirect(from, to, http.StatusFound)
}

// PermanentRedirect registers a route that redirects to another URI with a
// 301.
func (rt *Router) PermanentRedirect(from, to string) *Route {
	return rt.redirect(from, to, http.StatusMovedPermanently)
}

func (rt *Router) redirect(from, to string, status int) *Route {
	route := rt.Any(from, func(r *web.Request) *web.Response {
		return web.Redirect(destination(to, r)).WithStatus(status)
	})
	route.action = "redirect to " + to
	route.redirect = to

	return route
}

// View registers a GET route that renders a view, for a page that needs no
// handler of its own:
//
//	route.View("/about", "about", nil)
func (rt *Router) View(uri, name string, data any) *Route {
	route := rt.Get(uri, func(*web.Request) *web.Response {
		return web.View(name, data)
	})
	route.action = "view"

	return route
}

// Inertia registers a GET route that renders an Inertia page component,
// such as About, with no props, for pages without a handler. The route
// needs [inertia.Middleware].
func (rt *Router) Inertia(uri, component string) *Route {
	route := rt.Get(uri, func(*web.Request) *web.Response {
		return inertia.Render(component, nil)
	})
	route.action = "inertia " + component

	return route
}

// Fallback registers the handler for requests that match no route. In a
// router with a prefix or a domain, it answers only requests under that
// prefix or on that domain, and reads their parameters with PathValue. The
// rest of the path is its fallback parameter, so a fallback under /api reads
// users/7 for /api/users/7. The longest prefix wins, and a fallback with a
// domain wins over one without. A file in the public directory is served
// first.
func (rt *Router) Fallback(handler web.Handler) *Route {
	route := rt.route(nil, "{fallback...}", handler)
	route.action = functionName(handler)
	rt.table.fallbacks = append(rt.table.fallbacks, route)

	return route
}

// Static serves the files in dir to GET and HEAD requests that match no
// route. A directory is answered with its index.html.
func (rt *Router) Static(dir string) {
	rt.table.static = dir
}

// Prefix returns a router whose routes' paths start with prefix.
func (rt *Router) Prefix(prefix string) *Router {
	scoped := rt.derive()
	scoped.scope.prefix = join(rt.scope.prefix, prefix)

	return scoped
}

// Name returns a router whose routes' names start with prefix, after any
// prefix the router already has, so a group's names don't collide with the
// rest of the application's:
//
//	admin := route.Prefix("/admin").Name("admin.")
//	admin.Get("/", dashboard.Show).Name("dashboard") // admin.dashboard
func (rt *Router) Name(prefix string) *Router {
	scoped := rt.derive()
	scoped.scope.names = rt.scope.names + prefix

	return scoped
}

// Domain returns a router whose routes answer only on the given host. A
// label in braces is a parameter, read with PathValue as a path's are:
//
//	route.Domain("{account}.example.com").Get("/", accounts.Show)
//
// Routes with a domain are tried before routes without one, and a domain
// with fewer parameters before one with more, so admin.example.com answers
// before {account}.example.com whatever the order of registration.
func (rt *Router) Domain(domain string) *Router {
	scoped := rt.derive()
	scoped.scope.domain = domain

	return scoped
}

// Middleware returns a router whose routes run the given middleware, after
// any the router already has.
func (rt *Router) Middleware(middleware ...web.Middleware) *Router {
	scoped := rt.derive()
	scoped.scope.middleware = slices.Concat(rt.scope.middleware, middleware)

	return scoped
}

// Without returns a router whose routes skip middleware of the given types,
// wherever it was added: on a router, a route, or a middleware group. The
// type alone matches, so middleware.Throttle{} skips a middleware.Throttle
// with any limit. Global middleware has already run when the route is known,
// so it can't be skipped.
//
//	route.Without(middleware.ValidateCSRFToken{}).Post("/webhooks/stripe", webhooks.Stripe)
func (rt *Router) Without(middleware ...web.Middleware) *Router {
	scoped := rt.derive()
	scoped.scope.without = slices.Concat(rt.scope.without, middleware)

	return scoped
}

// WithHead returns a router whose routes' pages have the head metadata,
// over any the router already has, such as robots rules for an admin area:
//
//	admin := route.Prefix("/admin").WithHead(head.Head{Robots: "noindex, nofollow"})
//
// A route's own metadata wins over its routers', and what a handler merges
// with head.Merge wins over both.
func (rt *Router) WithHead(h head.Head) *Router {
	scoped := rt.derive()
	scoped.scope.heads = append(slices.Clone(rt.scope.heads), h)

	return scoped
}

// JSON returns a router whose routes answer errors as JSON whatever the
// request accepts, as API routes do.
func (rt *Router) JSON() *Router {
	scoped := rt.derive()
	scoped.scope.json = true

	return scoped
}

// Group calls register with rt, which reads well when a group's routes are
// declared in place:
//
//	route.Prefix("/admin").Group(func(route *routing.Router) {
//		route.Get("/", dashboard.Show)
//	})
func (rt *Router) Group(register func(route *Router)) {
	register(rt)
}

func (rt *Router) derive() *Router {
	return &Router{table: rt.table, scope: rt.scope}
}

func (rt *Router) route(methods []string, uri string, handler web.Handler) *Route {
	return &Route{
		scope:   rt.scope,
		methods: methods,
		uri:     join(rt.scope.prefix, uri),
		handler: handler,
		at:      caller(),
	}
}

// A Route is a registered route, returned so it can be named and given
// middleware, limits, and a timeout of its own. It starts with its router's
// scope, and its own settings change only it.
type Route struct {
	scope
	methods  []string
	uri      string
	name     string
	handler  web.Handler
	action   string
	raw      bool
	redirect string
	at       string
	// own names the parameters that [Route.Where] restricted, which the
	// route must have.
	own []string
}

// Name names the route, after its router's name prefix, so URLs can be
// generated to it:
//
//	route.Get("/users/{user}", users.Show).Name("users.show")
func (route *Route) Name(name string) *Route {
	route.name = route.names + name

	return route
}

// Middleware adds middleware to the route, after its router's.
func (route *Route) Middleware(middleware ...web.Middleware) *Route {
	route.middleware = slices.Concat(route.middleware, middleware)

	return route
}

// Without makes the route skip middleware of the given types.
func (route *Route) Without(middleware ...web.Middleware) *Route {
	route.without = slices.Concat(route.without, middleware)

	return route
}

// WithHead gives the route's page head metadata, over its routers':
//
//	route.View("/contact", views.Contact()).WithHead(head.Head{Title: "Contact Us"})
func (route *Route) WithHead(h head.Head) *Route {
	route.heads = append(slices.Clone(route.heads), h)

	return route
}

// String returns the route's methods and URI, such as "GET /users/{user}".
func (route *Route) String() string {
	methods := "ANY"
	if len(route.methods) > 0 {
		methods = strings.Join(route.methods, "|")
	}

	return methods + " " + route.domain + route.uri
}

// answered returns the methods the route answers, which include HEAD for
// a GET route.
func (route *Route) answered() []string {
	index := slices.Index(route.methods, http.MethodGet)
	if index < 0 || slices.Contains(route.methods, http.MethodHead) {
		return route.methods
	}

	return slices.Insert(slices.Clone(route.methods), index+1, http.MethodHead)
}

// stack returns the middleware the route runs, without those it excludes.
func (route *Route) stack() web.Stack {
	stack := web.Stack(slices.Clone(route.middleware))
	stack.Remove(route.without...)

	return stack
}

func (route *Route) info() web.Route {
	return web.Route{
		Name:       route.name,
		URI:        route.uri,
		Domain:     route.domain,
		Methods:    route.answered(),
		Handler:    route.action,
		Middleware: route.stack().Names(),
		Standard:   route.raw,
		Fields:     fields(route.uri),
		JSON:       route.json,
	}
}

// join joins a prefix and a URI into a path with one leading slash and no
// trailing one.
func join(prefix, uri string) string {
	joined := strings.Trim(prefix, "/") + "/" + strings.Trim(uri, "/")

	return "/" + strings.Trim(joined, "/")
}

const packagePath = "go.laravel.com/routing."

// caller returns the file and line that registered a route, for the errors
// reported when the application starts.
func caller() string {
	var pcs [16]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, packagePath) {
			dir, file := filepath.Split(frame.File)

			return fmt.Sprintf("%s:%d", filepath.Join(filepath.Base(dir), file), frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// functionName returns a handler's name, such as app/handlers/users.Show.
func functionName(handler web.Handler) string {
	if handler == nil {
		return ""
	}

	function := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
	if function == nil {
		return ""
	}

	// A method value's name ends in -fm.
	return strings.TrimSuffix(symbol.Unescape(function.Name()), "-fm")
}
