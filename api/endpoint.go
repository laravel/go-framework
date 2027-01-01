package api

import (
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.laravel.com/internal/apispec"
	"go.laravel.com/internal/symbol"
	"go.laravel.com/routing"
	"go.laravel.com/str"
	"go.laravel.com/web"
)

// Endpoint pairs a typed HTTP handler with OpenAPI metadata. Construct one
// with [Handle], [With], [Action], [ActionWith], or [Raw] and register it on
// an [*Router] returned by [On].
type Endpoint struct {
	handler      web.Handler
	buildHandler func(*endpointMeta) web.Handler
	meta         endpointMeta
}

func (e Endpoint) isZero() bool {
	return e.handler == nil && e.buildHandler == nil
}

type endpointMeta struct {
	operationID string
	summary     string
	description string
	tags        []string
	deprecated  bool
	handlerName string

	inputType  reflect.Type
	inputKind  inputKind
	outputType reflect.Type
	status     int

	examples      []exampleSpec
	responses     []extraResponseSpec
	params        map[string]ParamSpec
	customFilters []customFilterSpec
	security      []SecurityScheme
	public        bool
}

type inputKind uint8

const (
	inputNone inputKind = iota
	inputBody
	inputQueryResource
	inputIncludesResource
	inputQueryStruct
)

type exampleSpec struct {
	name  string
	value any
}

type extraResponseSpec struct {
	status      int
	description string
	bodyType    reflect.Type
}

type customFilterSpec struct {
	name        string
	description string
}

// ParamSpec describes the OpenAPI schema and documentation for a path
// parameter when it cannot be inferred from the route constraint or resource
// model. Build one with [ModelParam], [StringParam], [IntParam], or
// [UUIDParam].
type ParamSpec struct {
	schema      map[string]any
	modelType   reflect.Type
	description string
	example     any
}

// ModelParam builds a [ParamSpec] whose OpenAPI type matches model M's route
// key column (or the explicit column named by {param:column} in the route URI).
func ModelParam[M any]() ParamSpec {
	return ParamSpec{modelType: reflect.TypeFor[M]()}
}

// StringParam builds a string [ParamSpec].
func StringParam() ParamSpec {
	return ParamSpec{schema: map[string]any{"type": "string"}}
}

// IntParam builds an integer [ParamSpec].
func IntParam() ParamSpec {
	return ParamSpec{schema: map[string]any{"type": "integer"}}
}

// UUIDParam builds a UUID string [ParamSpec].
func UUIDParam() ParamSpec {
	return ParamSpec{schema: map[string]any{"type": "string", "format": "uuid"}}
}

// Description sets the OpenAPI description for this path parameter.
func (p ParamSpec) Description(text string) ParamSpec {
	p.description = text
	return p
}

// Example sets an example value for this path parameter.
func (p ParamSpec) Example(value any) ParamSpec {
	p.example = value
	return p
}

// Enum restricts a parameter's OpenAPI schema to the given allowed values.
func (p ParamSpec) Enum(values ...string) ParamSpec {
	s := cloneSchemaMap(p.schema)
	if s == nil {
		s = map[string]any{"type": "string"}
	}
	enums := make([]any, len(values))
	for i, v := range values {
		enums[i] = v
	}
	s["enum"] = enums
	p.schema = s
	return p
}

// Pattern adds a regular expression pattern to a string parameter's OpenAPI
// schema.
func (p ParamSpec) Pattern(pattern string) ParamSpec {
	s := cloneSchemaMap(p.schema)
	if s == nil {
		s = map[string]any{"type": "string"}
	}
	s["pattern"] = pattern
	p.schema = s
	return p
}

// SecurityScheme describes an OpenAPI security scheme attached to a route or
// group when using custom authentication middleware such as auth.Via.
type SecurityScheme struct {
	Key          string
	Type         string // "http" or "apiKey"
	Scheme       string // "bearer", "basic"
	BearerFormat string
	In           string // "header", "query", "cookie"
	Name         string // header, query, or cookie name
	Description  string
}

// BearerSecurity describes an HTTP Bearer token security scheme.
func BearerSecurity() SecurityScheme {
	return SecurityScheme{
		Key:    "bearer",
		Type:   "http",
		Scheme: "bearer",
	}
}

// BasicSecurity describes an HTTP Basic authentication security scheme.
func BasicSecurity() SecurityScheme {
	return SecurityScheme{
		Key:    "basic",
		Type:   "http",
		Scheme: "basic",
	}
}

// APIKeyHeader describes an API key passed in an HTTP request header such as
// X-API-Key.
func APIKeyHeader(header string) SecurityScheme {
	return SecurityScheme{
		Key:  securityKey("api_key", header),
		Type: "apiKey",
		In:   "header",
		Name: header,
	}
}

// APIKeyQuery describes an API key passed in a query parameter such as
// api_key.
func APIKeyQuery(param string) SecurityScheme {
	return SecurityScheme{
		Key:  securityKey("api_key", param),
		Type: "apiKey",
		In:   "query",
		Name: param,
	}
}

// WithDescription returns a copy of s with an OpenAPI scheme description.
func (s SecurityScheme) WithDescription(text string) SecurityScheme {
	s.Description = text
	return s
}

func securityKey(prefix, name string) string {
	cleaned := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('_')
	for _, r := range cleaned {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.TrimRight(b.String(), "_")
}

type apiInputParser interface {
	parseAPIInput(r *web.Request, meta *endpointMeta) (any, error)
}

type queryResourceTyper interface {
	apiQueryResourceType() reflect.Type
}

type includesResourceTyper interface {
	apiIncludesResourceType() reflect.Type
}

var (
	queryResourceTyperType    = reflect.TypeFor[queryResourceTyper]()
	includesResourceTyperType = reflect.TypeFor[includesResourceTyper]()
)

// Handle adapts a typed handler without a parsed request body or query struct
// into an [Endpoint]:
//
//	v1.Get("/me", api.Handle(users.Me))
func Handle[Out any](fn func(r *web.Request) (Out, error)) Endpoint {
	status, bodyType := inferOutputSpec(reflect.TypeFor[Out]())
	return Endpoint{
		handler: func(r *web.Request) *web.Response {
			out, err := fn(r)
			return encodeOutput(out, err)
		},
		meta: endpointMeta{
			handlerName: handlerFuncName(fn),
			outputType:  bodyType,
			status:      status,
		},
	}
}

// With adapts a typed handler with a parsed input into an [Endpoint].
//
// When In is [Query] or [Includes], Laravel parses and validates the query
// string against the resource's api tags. For other struct types, GET, HEAD,
// and DELETE routes strictly bind and validate In from the query string
// (returning 400 on errors), while POST, PUT, and PATCH routes bind, authorize,
// and validate In from the request body with r.Validate (returning 422 on
// validation errors).
func With[In, Out any](fn func(r *web.Request, in In) (Out, error)) Endpoint {
	inType := reflect.TypeFor[In]()
	kind := classifyInputType(inType)
	status, bodyType := inferOutputSpec(reflect.TypeFor[Out]())

	return Endpoint{
		buildHandler: func(meta *endpointMeta) web.Handler {
			return func(r *web.Request) *web.Response {
				in, err := parseInput[In](r, kind, meta)
				if err != nil {
					return web.Fail(err)
				}
				out, err := fn(r, in)
				return encodeOutput(out, err)
			}
		},
		meta: endpointMeta{
			handlerName: handlerFuncName(fn),
			inputType:   inType,
			inputKind:   kind,
			outputType:  bodyType,
			status:      status,
		},
	}
}

// Action adapts a handler that returns only an error into an [Endpoint] that
// responds with 204 No Content on nil and delegates errors to web.Fail:
//
//	v1.Delete("/projects/{project}", api.Action(projects.Destroy))
func Action(fn func(r *web.Request) error) Endpoint {
	return Endpoint{
		handler: func(r *web.Request) *web.Response {
			if err := fn(r); err != nil {
				return web.Fail(err)
			}
			return web.NoContent()
		},
		meta: endpointMeta{
			handlerName: handlerFuncName(fn),
			status:      http.StatusNoContent,
		},
	}
}

// ActionWith adapts a handler that accepts a parsed input and returns only an
// error into an [Endpoint] that responds with 204 No Content on nil.
func ActionWith[In any](fn func(r *web.Request, in In) error) Endpoint {
	inType := reflect.TypeFor[In]()
	kind := classifyInputType(inType)

	return Endpoint{
		buildHandler: func(meta *endpointMeta) web.Handler {
			return func(r *web.Request) *web.Response {
				in, err := parseInput[In](r, kind, meta)
				if err != nil {
					return web.Fail(err)
				}
				if err := fn(r, in); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			}
		},
		meta: endpointMeta{
			handlerName: handlerFuncName(fn),
			inputType:   inType,
			inputKind:   kind,
			status:      http.StatusNoContent,
		},
	}
}

// Raw adapts a standard [web.Handler] into an [Endpoint] so streaming,
// binary, or custom handlers can still be documented in OpenAPI with
// [Endpoint.Response] and [Endpoint.Summary].
func Raw(fn web.Handler) Endpoint {
	return Endpoint{
		handler: fn,
		meta: endpointMeta{
			handlerName: handlerFuncName(fn),
			status:      http.StatusOK,
		},
	}
}

func classifyInputType(t reflect.Type) inputKind {
	if t.Implements(queryResourceTyperType) {
		return inputQueryResource
	}
	if t.Implements(includesResourceTyperType) {
		return inputIncludesResource
	}
	return inputBody
}

func parseInput[In any](r *web.Request, kind inputKind, meta *endpointMeta) (In, error) {
	var zero In
	inType := reflect.TypeFor[In]()

	switch kind {
	case inputQueryResource, inputIncludesResource:
		if inType.Kind() == reflect.Pointer {
			val, err := reflect.New(inType.Elem()).Elem().Interface().(apiInputParser).parseAPIInput(r, meta)
			if err != nil {
				return zero, err
			}
			ptr := reflect.New(inType.Elem())
			ptr.Elem().Set(reflect.ValueOf(val))
			return ptr.Interface().(In), nil
		}
		val, err := any(zero).(apiInputParser).parseAPIInput(r, meta)
		if err != nil {
			return zero, err
		}
		return val.(In), nil
	default:
		var dst In
		var target any
		if inType.Kind() == reflect.Pointer {
			ptr := reflect.New(inType.Elem())
			dst = ptr.Interface().(In)
			target = dst
		} else {
			target = &dst
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete {
			if err := apispec.BindStrictQuery(r, target); err != nil {
				return zero, err
			}
			return dst, nil
		}
		if err := r.ValidateInto(target); err != nil {
			return zero, err
		}
		return dst, nil
	}
}

func (m *endpointMeta) customFilterNames() []string {
	if m == nil || len(m.customFilters) == 0 {
		return nil
	}
	names := make([]string, len(m.customFilters))
	for i, cf := range m.customFilters {
		names[i] = cf.name
	}
	return names
}

func (m endpointMeta) clone() endpointMeta {
	cp := m
	cp.tags = slices.Clone(m.tags)
	cp.examples = slices.Clone(m.examples)
	cp.responses = slices.Clone(m.responses)
	cp.customFilters = slices.Clone(m.customFilters)
	cp.security = slices.Clone(m.security)
	if m.params != nil {
		cp.params = make(map[string]ParamSpec, len(m.params))
		for k, v := range m.params {
			cp.params[k] = v
		}
	}
	return cp
}

// ID sets the OpenAPI operationId for this endpoint.
func (e Endpoint) ID(id string) Endpoint {
	e.meta = e.meta.clone()
	e.meta.operationID = id
	return e
}

// Summary sets the short OpenAPI operation summary.
func (e Endpoint) Summary(text string) Endpoint {
	e.meta = e.meta.clone()
	e.meta.summary = text
	return e
}

// Description sets the Markdown OpenAPI operation description.
func (e Endpoint) Description(text string) Endpoint {
	e.meta = e.meta.clone()
	e.meta.description = text
	return e
}

// Tag adds one or more OpenAPI tags used to group endpoints in documentation.
func (e Endpoint) Tag(tags ...string) Endpoint {
	e.meta = e.meta.clone()
	e.meta.tags = appendUnique(e.meta.tags, tags...)
	return e
}

// Deprecated marks the endpoint as deprecated in OpenAPI.
func (e Endpoint) Deprecated() Endpoint {
	e.meta = e.meta.clone()
	e.meta.deprecated = true
	return e
}

// Example attaches a named request body example. Every example is validated
// against the input type, its validation Rules(), and its JSON Schema when
// building or exporting the OpenAPI document.
func (e Endpoint) Example(name string, value any) Endpoint {
	e.meta = e.meta.clone()
	e.meta.examples = append(e.meta.examples, exampleSpec{name: name, value: value})
	return e
}

// Response documents an additional (or override) HTTP response status and
// optional Go body type in OpenAPI:
//
//	ep.Response(http.StatusConflict, "Project name already exists", ConflictError{})
func (e Endpoint) Response(status int, description string, body ...any) Endpoint {
	e.meta = e.meta.clone()
	var bodyType reflect.Type
	if len(body) > 0 && body[0] != nil {
		bodyType = reflect.TypeOf(body[0])
	}
	e.meta.responses = append(e.meta.responses, extraResponseSpec{
		status:      status,
		description: description,
		bodyType:    bodyType,
	})
	return e
}

// Param sets OpenAPI schema and documentation metadata for a URL path
// parameter named name.
func (e Endpoint) Param(name string, spec ParamSpec) Endpoint {
	e.meta = e.meta.clone()
	if e.meta.params == nil {
		e.meta.params = map[string]ParamSpec{}
	}
	e.meta.params[name] = spec
	return e
}

// Filter documents a custom filter[name] query parameter handled via
// [ResourceQuery.Filter] in OpenAPI.
func (e Endpoint) Filter(name, description string) Endpoint {
	e.meta = e.meta.clone()
	e.meta.customFilters = append(e.meta.customFilters, customFilterSpec{name: name, description: description})
	return e
}

// Security declares explicit OpenAPI security schemes for this endpoint, such
// as [APIKeyHeader] or [BearerSecurity] when using a custom auth.Via guard.
func (e Endpoint) Security(schemes ...SecurityScheme) Endpoint {
	e.meta = e.meta.clone()
	e.meta.security = append(e.meta.security, schemes...)
	e.meta.public = false
	return e
}

// Public marks the endpoint as unauthenticated in OpenAPI, clearing any
// inherited security schemes.
func (e Endpoint) Public() Endpoint {
	e.meta = e.meta.clone()
	e.meta.security = nil
	e.meta.public = true
	return e
}

// Router wraps a [*routing.Router] to register typed API endpoints while
// preserving every feature of [routing.Router] (prefixes, domains, middleware,
// constraints, route names, limits, and timeouts).
type Router struct {
	router   *routing.Router
	tags     []string
	security []SecurityScheme
	public   bool
}

// On wraps route in an [*Router] for registering typed API endpoints:
//
//	func API(route *routing.Router, cfg *config.Config) {
//		v1 := api.On(route.Prefix("/v1"))
//		v1.Get("/projects", api.With(projects.Index)).Summary("List projects")
//	}
func On(route *routing.Router) *Router {
	return &Router{router: route}
}

func (rt *Router) derive(inner *routing.Router) *Router {
	return &Router{
		router:   inner,
		tags:     slices.Clone(rt.tags),
		security: slices.Clone(rt.security),
		public:   rt.public,
	}
}

// Prefix returns a derived [*Router] that prepends prefix to every route URI.
func (rt *Router) Prefix(prefix string) *Router {
	return rt.derive(rt.router.Prefix(prefix))
}

// Name returns a derived [*Router] that prepends prefix to every route name.
func (rt *Router) Name(prefix string) *Router {
	return rt.derive(rt.router.Name(prefix))
}

// Domain returns a derived [*Router] scoped to the given host pattern.
func (rt *Router) Domain(domain string) *Router {
	return rt.derive(rt.router.Domain(domain))
}

// Middleware returns a derived [*Router] that appends middleware to every
// route registered through it.
func (rt *Router) Middleware(middleware ...web.Middleware) *Router {
	return rt.derive(rt.router.Middleware(middleware...))
}

// Without returns a derived [*Router] excluding middleware of the given types.
func (rt *Router) Without(middleware ...web.Middleware) *Router {
	return rt.derive(rt.router.Without(middleware...))
}

// Where returns a derived [*Router] applying constraint to parameter name on
// routes that declare it.
func (rt *Router) Where(name string, constraint routing.Constraint) *Router {
	return rt.derive(rt.router.Where(name, constraint))
}

// Limits returns a derived [*Router] overriding request body limits.
func (rt *Router) Limits(limits web.Limits) *Router {
	return rt.derive(rt.router.Limits(limits))
}

// Timeout returns a derived [*Router] overriding handler timeouts.
func (rt *Router) Timeout(timeout time.Duration) *Router {
	return rt.derive(rt.router.Timeout(timeout))
}

// Tag returns a derived [*Router] that adds tags to every endpoint registered
// through it.
func (rt *Router) Tag(tags ...string) *Router {
	cp := rt.derive(rt.router)
	cp.tags = appendUnique(cp.tags, tags...)
	return cp
}

// Security returns a derived [*Router] that attaches explicit OpenAPI security
// schemes to every endpoint registered through it.
func (rt *Router) Security(schemes ...SecurityScheme) *Router {
	cp := rt.derive(rt.router)
	cp.security = append(cp.security, schemes...)
	cp.public = false
	return cp
}

// Public returns a derived [*Router] whose endpoints are marked unauthenticated
// in OpenAPI unless overridden on a child route.
func (rt *Router) Public() *Router {
	cp := rt.derive(rt.router)
	cp.security = nil
	cp.public = true
	return cp
}

// Group invokes fn with rt so grouped API routes can be declared inline.
func (rt *Router) Group(fn func(route *Router)) {
	fn(rt)
}

// Get registers a GET (and HEAD) API endpoint.
func (rt *Router) Get(uri string, ep Endpoint) *Route {
	return rt.Match([]string{http.MethodGet}, uri, ep)
}

// Post registers a POST API endpoint.
func (rt *Router) Post(uri string, ep Endpoint) *Route {
	return rt.Match([]string{http.MethodPost}, uri, ep)
}

// Put registers a PUT API endpoint.
func (rt *Router) Put(uri string, ep Endpoint) *Route {
	return rt.Match([]string{http.MethodPut}, uri, ep)
}

// Patch registers a PATCH API endpoint.
func (rt *Router) Patch(uri string, ep Endpoint) *Route {
	return rt.Match([]string{http.MethodPatch}, uri, ep)
}

// Delete registers a DELETE API endpoint.
func (rt *Router) Delete(uri string, ep Endpoint) *Route {
	return rt.Match([]string{http.MethodDelete}, uri, ep)
}

// Match registers an API endpoint for the given HTTP methods.
func (rt *Router) Match(methods []string, uri string, ep Endpoint) *Route {
	meta := ep.meta.clone()
	if len(rt.tags) > 0 {
		meta.tags = appendUnique(slices.Clone(rt.tags), meta.tags...)
	}
	if !meta.public && len(meta.security) == 0 {
		if rt.public {
			meta.public = true
		} else if len(rt.security) > 0 {
			meta.security = slices.Clone(rt.security)
		}
	}

	metaPtr := &meta
	handler := ep.handler
	if ep.buildHandler != nil {
		handler = ep.buildHandler(metaPtr)
	}

	r := rt.router.Match(methods, uri, handler)
	if metaPtr.public && apispec.StripRequiredAuth != nil {
		apispec.StripRequiredAuth(r)
	}
	apispec.AttachRoute(r, metaPtr)

	return &Route{route: r, meta: metaPtr}
}

// ResourceRoutes defines standard CRUD API endpoints for [Router.Resource].
// Any zero-value Endpoint field is skipped.
type ResourceRoutes struct {
	Index   Endpoint
	Store   Endpoint
	Show    Endpoint
	Update  Endpoint
	Destroy Endpoint

	// Parameter overrides the member path parameter name (defaults to singular
	// snake_case of the resource name).
	Parameter string
}

// Resource registers the non-empty CRUD endpoints in res under /<name> and
// /<name>/{<param>}, naming each route "<name>.<action>".
func (rt *Router) Resource(name string, res ResourceRoutes) {
	name = strings.Trim(name, "/")
	param := res.Parameter
	if param == "" {
		param = strings.ReplaceAll(str.Singular(name), "-", "_")
	}
	collection := "/" + name
	member := collection + "/{" + param + "}"

	if !res.Index.isZero() {
		rt.Get(collection, res.Index).Name(name + ".index")
	}
	if !res.Store.isZero() {
		rt.Post(collection, res.Store).Name(name + ".store")
	}
	if !res.Show.isZero() {
		rt.Get(member, res.Show).Name(name + ".show")
	}
	if !res.Update.isZero() {
		rt.Patch(member, res.Update).Name(name + ".update")
	}
	if !res.Destroy.isZero() {
		rt.Delete(member, res.Destroy).Name(name + ".destroy")
	}
}

// Route represents a registered API route. Chain routing methods ([Route.Name],
// [Route.Middleware], [Route.Where]) alongside OpenAPI metadata methods
// ([Route.Summary], [Route.Example], [Route.Param], [Route.Response]).
type Route struct {
	route *routing.Route
	meta  *endpointMeta
}

// Name assigns a route name, prefixed by any name prefix on its router.
func (r *Route) Name(name string) *Route {
	r.route.Name(name)
	return r
}

// Middleware appends middleware to this route.
func (r *Route) Middleware(middleware ...web.Middleware) *Route {
	r.route.Middleware(middleware...)
	return r
}

// Without excludes middleware of the given types from this route.
func (r *Route) Without(middleware ...web.Middleware) *Route {
	r.route.Without(middleware...)
	return r
}

// Where restricts route parameter name with constraint.
func (r *Route) Where(name string, constraint routing.Constraint) *Route {
	r.route.Where(name, constraint)
	return r
}

// Limits overrides request body limits for this route.
func (r *Route) Limits(limits web.Limits) *Route {
	r.route.Limits(limits)
	return r
}

// Timeout overrides the handler timeout for this route.
func (r *Route) Timeout(timeout time.Duration) *Route {
	r.route.Timeout(timeout)
	return r
}

// ID sets the OpenAPI operationId for this route.
func (r *Route) ID(id string) *Route {
	r.meta.operationID = id
	return r
}

// Summary sets the short OpenAPI operation summary.
func (r *Route) Summary(text string) *Route {
	r.meta.summary = text
	return r
}

// Description sets the Markdown OpenAPI operation description.
func (r *Route) Description(text string) *Route {
	r.meta.description = text
	return r
}

// Tag adds one or more OpenAPI tags to this route.
func (r *Route) Tag(tags ...string) *Route {
	r.meta.tags = appendUnique(r.meta.tags, tags...)
	return r
}

// Deprecated marks this route as deprecated in OpenAPI.
func (r *Route) Deprecated() *Route {
	r.meta.deprecated = true
	return r
}

// Example attaches a named request body example validated against the input
// type, its validation Rules(), and its JSON Schema when building or exporting
// the OpenAPI document.
func (r *Route) Example(name string, value any) *Route {
	r.meta.examples = append(r.meta.examples, exampleSpec{name: name, value: value})
	return r
}

// Response documents an additional (or override) HTTP response status and
// optional body type in OpenAPI.
func (r *Route) Response(status int, description string, body ...any) *Route {
	var bodyType reflect.Type
	if len(body) > 0 && body[0] != nil {
		bodyType = reflect.TypeOf(body[0])
	}
	r.meta.responses = append(r.meta.responses, extraResponseSpec{
		status:      status,
		description: description,
		bodyType:    bodyType,
	})
	return r
}

// Param sets OpenAPI schema and documentation metadata for a URL path
// parameter named name.
func (r *Route) Param(name string, spec ParamSpec) *Route {
	if r.meta.params == nil {
		r.meta.params = map[string]ParamSpec{}
	}
	r.meta.params[name] = spec
	return r
}

// Filter documents a custom filter[name] query parameter handled via
// [ResourceQuery.Filter] in OpenAPI.
func (r *Route) Filter(name, description string) *Route {
	r.meta.customFilters = append(r.meta.customFilters, customFilterSpec{name: name, description: description})
	return r
}

// Security declares explicit OpenAPI security schemes for this route.
func (r *Route) Security(schemes ...SecurityScheme) *Route {
	r.meta.security = append(r.meta.security, schemes...)
	r.meta.public = false
	return r
}

// Public marks this route as unauthenticated at runtime (excluding any
// inherited authentication enforcement middleware) and in OpenAPI.
func (r *Route) Public() *Route {
	r.meta.security = nil
	r.meta.public = true
	if apispec.StripRequiredAuth != nil {
		apispec.StripRequiredAuth(r.route)
	}
	return r
}

func appendUnique(dst []string, items ...string) []string {
	for _, item := range items {
		if item != "" && !slices.Contains(dst, item) {
			dst = append(dst, item)
		}
	}
	return dst
}

func handlerFuncName(fn any) string {
	rv := reflect.ValueOf(fn)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return ""
	}
	f := runtime.FuncForPC(rv.Pointer())
	if f == nil {
		return ""
	}
	return strings.TrimSuffix(symbol.Unescape(f.Name()), "-fm")
}

func cloneSchemaMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
