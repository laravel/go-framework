// Package urls generates URLs to the application's paths and named routes,
// and signs URLs so the application can tell they haven't been changed.
//
// Its functions read the application from ctx. In a request, URLs start at
// the host the visitor used, and elsewhere, such as in a job or a command,
// at the application's URL, APP_URL:
//
//	link, err := urls.Route(r, "users.show", "user", 7)
package urls

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/internal/scope"
)

// Params are the values for a route's parameters, by name. A route's
// parameters are usually given as names and values in pairs, as in
// Route("posts.show", "post", 7). Pass one Params instead when your code
// builds the parameters as it runs. Values that match
// no parameter become the URL's query string. A nil value is left out, as
// if it weren't given, and so is an empty value for an optional parameter.
//
// A model stands for its route key, or for the column that the route's
// parameter names, as slug in {post:slug}, as [Generator.RouteKey] decides.
// Every other value is formatted as [fmt.Sprint] does, so a type with a
// String method decides how it appears. Values are then escaped, so a value with a space
// or a slash can't change the URL's shape. A wildcard parameter keeps its
// slashes. A slice in the query string repeats its key, as in
// tags[]=go&tags[]=web. A domain parameter appears in lowercase.
type Params map[string]any

// A NamedRoute is what the generator needs to know about a named route.
type NamedRoute struct {
	// URI is the route's path, such as /users/{user}.
	URI string
	// Domain is the route's host, such as {account}.example.com, or "" for a
	// route that answers on any host.
	Domain string
}

// Params returns the names of the route's parameters, those of its domain
// first: account and user for {account}.example.com and /users/{user:slug}.
func (route NamedRoute) Params() []string {
	var names []string
	for _, part := range route.parts() {
		if name, _, kind := parsePart(part); kind != literal {
			names = append(names, name)
		}
	}

	return names
}

// parts returns the labels of the route's domain and the segments of its
// path.
func (route NamedRoute) parts() []string {
	return slices.Concat(strings.Split(route.Domain, "."), strings.Split(route.URI, "/"))
}

// A Generator builds URLs.
type Generator struct {
	// Root is the scheme and host that URLs start with, such as
	// https://example.com.
	Root string
	// Key signs URLs. It is the application key as written in APP_KEY.
	Key string
	// PreviousKeys are keys that signed URLs before Key did. Their
	// signatures stay valid.
	PreviousKeys []string
	// Ignore names query parameters that may change without breaking a
	// signature, such as utm_source.
	Ignore []string
	// Lookup finds a route by its name.
	Lookup func(name string) (NamedRoute, bool)
	// RouteKey returns what a URL holds for a parameter's value: for a
	// model, its route key, or the column that the route's parameter
	// names, such as slug in {post:slug}, which column is "" without. It
	// returns any other value as it is. Nil leaves every value as it is.
	RouteKey func(value any, column string) (any, error)
	// Now returns the current time, which temporary signed URLs expire
	// from. Nil means time.Now.
	Now func() time.Time
}

// WithRoot returns a copy of g whose URLs start with root.
func (g *Generator) WithRoot(root string) *Generator {
	clone := *g
	clone.Root = root

	return &clone
}

// application is what package urls reads from the application that a
// context carries: its generator, rooted at the request's host in a
// request, and at APP_URL elsewhere.
type application interface {
	URLs() *Generator
}

// generatorOf returns the generator of the application that ctx carries.
// function names the exported function that needed it, for the panic.
func generatorOf(ctx context.Context, function string) *Generator {
	return scope.Get[application](ctx, function).URLs()
}

// To returns the URL to path, as [Generator.To] does, with the generator
// of the application that ctx carries:
//
//	link := urls.To(r, "/about")
func To(ctx context.Context, path string) string {
	return generatorOf(ctx, "urls.To").To(path)
}

// Route returns the URL to the named route, as [Generator.Route] does,
// with the generator of the application that ctx carries:
//
//	link, err := urls.Route(r, "posts.show", "post", &post)
func Route(ctx context.Context, name string, params ...any) (string, error) {
	return generatorOf(ctx, "urls.Route").Route(name, params...)
}

// Has reports whether the application that ctx carries has a route named
// name:
//
//	if urls.Has(r, "dashboard") {
//		return web.RedirectRoute("dashboard")
//	}
func Has(ctx context.Context, name string) bool {
	_, ok := generatorOf(ctx, "urls.Has").lookup(name)

	return ok
}

// SignedRoute returns the URL to the named route with a signature, as
// [Generator.SignedRoute] does, with the generator of the application that
// ctx carries:
//
//	link, err := urls.SignedRoute(ctx, "unsubscribe", "user", user.ID)
func SignedRoute(ctx context.Context, name string, params ...any) (string, error) {
	return generatorOf(ctx, "urls.SignedRoute").SignedRoute(name, params...)
}

// TemporarySignedRoute returns a signed URL to the named route that stops
// working after lifetime, as [Generator.TemporarySignedRoute] does, with
// the generator of the application that ctx carries:
//
//	link, err := urls.TemporarySignedRoute(ctx, "invitations.accept", 7*24*time.Hour, "event", event.ID)
func TemporarySignedRoute(ctx context.Context, name string, lifetime time.Duration, params ...any) (string, error) {
	return generatorOf(ctx, "urls.TemporarySignedRoute").TemporarySignedRoute(name, lifetime, params...)
}

// TemporarySignedRouteUntil returns a signed URL to the named route that
// stops working at expires, as [Generator.TemporarySignedRouteUntil] does,
// with the generator of the application that ctx carries:
//
//	link, err := urls.TemporarySignedRouteUntil(ctx, "invoices.pay", invoice.DueAt, "invoice", invoice.ID)
func TemporarySignedRouteUntil(ctx context.Context, name string, expires time.Time, params ...any) (string, error) {
	return generatorOf(ctx, "urls.TemporarySignedRouteUntil").TemporarySignedRouteUntil(name, expires, params...)
}

// TemporarySignedURL returns the URL to path, with query, signed so that it
// stops working after lifetime, as [Generator.TemporarySignedURL] does,
// with the generator of the application that ctx carries.
func TemporarySignedURL(ctx context.Context, path string, lifetime time.Duration, query url.Values) (string, error) {
	return generatorOf(ctx, "urls.TemporarySignedURL").TemporarySignedURL(path, lifetime, query)
}

// TemporarySignedURLUntil returns the URL to path, with query, signed so
// that it stops working at expires, as [Generator.TemporarySignedURLUntil]
// does, with the generator of the application that ctx carries.
func TemporarySignedURLUntil(ctx context.Context, path string, expires time.Time, query url.Values) (string, error) {
	return generatorOf(ctx, "urls.TemporarySignedURLUntil").TemporarySignedURLUntil(path, expires, query)
}

// Verify checks the signature of the URL a request arrived with, as
// [Generator.Verify] does, with the generator of the application that ctx
// carries:
//
//	if err := urls.Verify(r, r.URL); err != nil {
//		return web.Abort(http.StatusForbidden)
//	}
func Verify(ctx context.Context, link *url.URL, ignore ...string) error {
	return generatorOf(ctx, "urls.Verify").Verify(link, ignore...)
}

// To returns the URL to path. A path that is already a URL, such as
// https://laravel.com, //cdn.example.com/app.js, mailto:taylor@laravel.com,
// or #comments, is returned unchanged.
func (g *Generator) To(path string) string {
	if link, err := url.Parse(path); err == nil && (link.Scheme != "" || link.Host != "") || strings.HasPrefix(path, "#") {
		return path
	}

	return normalizeRoot(g.Root) + "/" + strings.TrimLeft(path, "/")
}

// Route returns the URL to the route with the given name. Give its
// parameters as names and values in pairs, or as one [Params]:
//
//	link, err := g.Route("posts.show", "post", post.ID)
//
// It fails when no route has the name, when the parameters aren't pairs,
// when a required parameter is missing or empty, when an optional
// parameter has a value and one before it doesn't, when a domain
// parameter isn't one host label, or when RouteKey fails, as for a model
// without the column the route names.
func (g *Generator) Route(name string, params ...any) (string, error) {
	values, err := paramsOf(params)
	if err != nil {
		return "", fmt.Errorf("urls: route %q: %w", name, err)
	}

	return g.route(name, values)
}

// paramsOf reads a route's parameters: one Params, or names and values in
// pairs.
func paramsOf(params []any) (Params, error) {
	if len(params) == 1 {
		if values, ok := params[0].(Params); ok {
			return values, nil
		}
	}
	if len(params)%2 != 0 {
		return nil, errors.New("give the parameters as names and values in pairs, or as one urls.Params")
	}

	values := make(Params, len(params)/2)
	for i := 0; i < len(params); i += 2 {
		key, ok := params[i].(string)
		if !ok {
			return nil, fmt.Errorf("the parameter name %v isn't a string", params[i])
		}
		values[key] = params[i+1]
	}

	return values, nil
}

// lookup finds the route named name.
func (g *Generator) lookup(name string) (NamedRoute, bool) {
	if g.Lookup == nil {
		return NamedRoute{}, false
	}

	return g.Lookup(name)
}

// route returns the URL to the named route with its parameters.
func (g *Generator) route(name string, params Params) (string, error) {
	route, ok := g.lookup(name)
	if !ok {
		return "", fmt.Errorf("urls: no route is named %q", name)
	}
	fields := fieldsOf(route)
	params, err := g.keys(fields, params)
	if err != nil {
		return "", fmt.Errorf("urls: route %q: %w", name, err)
	}

	query := url.Values{}
	for key, value := range params {
		if _, isParameter := fields[key]; value != nil && !isParameter {
			addQuery(query, key, value)
		}
	}

	path, err := fill(route.URI, params)
	if err != nil {
		return "", fmt.Errorf("urls: route %q: %w", name, err)
	}

	root := g.Root
	if route.Domain != "" {
		host, err := fillDomain(route.Domain, params)
		if err != nil {
			return "", fmt.Errorf("urls: route %q: %w", name, err)
		}
		root = withHost(root, host)
	}

	link := join(root, path)
	if len(query) > 0 {
		link += "?" + query.Encode()
	}

	return link, nil
}

// keys returns params with each value replaced by what the URL holds for
// it, as RouteKey decides from the field its parameter names.
func (g *Generator) keys(fields map[string]string, params Params) (Params, error) {
	if g.RouteKey == nil {
		return params, nil
	}

	keyed := make(Params, len(params))
	for name, value := range params {
		if value == nil {
			continue
		}
		key, err := g.RouteKey(value, fields[name])
		if err != nil {
			return nil, fmt.Errorf("the %q parameter: %w", name, err)
		}
		keyed[name] = key
	}

	return keyed, nil
}

// fieldsOf returns the parameters of a route's domain and path by name,
// each with the field it names after a colon, as slug in {post:slug}, or "".
func fieldsOf(route NamedRoute) map[string]string {
	fields := map[string]string{}
	for _, part := range route.parts() {
		if name, field, kind := parsePart(part); kind != literal {
			fields[name] = field
		}
	}

	return fields
}

// normalizeRoot lowercases the scheme and host and drops the scheme's default
// port, so a URL is signed and verified in one form.
func normalizeRoot(root string) string {
	root = strings.ToLower(strings.TrimRight(root, "/"))
	if rest, ok := strings.CutPrefix(root, "http://"); ok {
		return "http://" + strings.TrimSuffix(rest, ":80")
	}
	if rest, ok := strings.CutPrefix(root, "https://"); ok {
		return "https://" + strings.TrimSuffix(rest, ":443")
	}

	return root
}

// join puts path on root in the one form that a route's URL is signed and
// verified in, without a trailing slash, so the home page is the root alone.
func join(root, path string) string {
	return normalizeRoot(root) + strings.TrimRight(path, "/")
}

// withHost swaps the host in root for host, keeping the scheme and the port.
func withHost(root, host string) string {
	parsed, err := url.Parse(root)
	if err != nil {
		return root
	}
	if port := parsed.Port(); port != "" {
		host += ":" + port
	}

	return parsed.Scheme + "://" + host
}

// fill replaces each {name}, {name?}, and {name...} in a route's path with
// its value from params. A nil or empty value is a missing one, and an
// optional parameter can't have a value when one before it doesn't, since
// the path would put the value in the wrong place.
func fill(pattern string, params Params) (string, error) {
	segments := strings.Split(pattern, "/")
	filled := make([]string, 0, len(segments))
	leftOut := ""

	for _, segment := range segments {
		name, _, kind := parsePart(segment)
		if kind == literal {
			filled = append(filled, segment)
			continue
		}

		value, given := valueOf(params, name)
		switch {
		case !given && kind == optional:
			leftOut = cmp.Or(leftOut, name)
		case !given:
			return "", fmt.Errorf("missing the %q parameter", name)
		case leftOut != "":
			return "", fmt.Errorf("%q is given, but %q before it isn't", name, leftOut)
		case kind == wildcard:
			parts := strings.Split(value, "/")
			for i, part := range parts {
				parts[i] = url.PathEscape(part)
			}
			filled = append(filled, strings.Join(parts, "/"))
		default:
			filled = append(filled, url.PathEscape(value))
		}
	}

	return strings.Join(filled, "/"), nil
}

// fillDomain replaces each {name} in a route's domain with its value from
// params, which must be one host label.
func fillDomain(pattern string, params Params) (string, error) {
	labels := strings.Split(pattern, ".")
	for i, label := range labels {
		name, _, kind := parsePart(label)
		if kind == literal {
			continue
		}

		value, given := valueOf(params, name)
		if !given {
			return "", fmt.Errorf("missing the %q parameter", name)
		}
		if !isHostLabel(value) {
			return "", fmt.Errorf("the domain parameter %q must be one host label, such as acme, not %q", name, value)
		}
		labels[i] = strings.ToLower(value)
	}

	return strings.Join(labels, "."), nil
}

// valueOf returns a parameter's value as text, and whether it has one.
func valueOf(params Params, name string) (string, bool) {
	value := params[name]
	if value == nil {
		return "", false
	}

	text := fmt.Sprint(value)

	return text, text != ""
}

func isHostLabel(label string) bool {
	return strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
}

type kind int

const (
	literal kind = iota
	parameter
	optional
	wildcard
)

// parsePart parses one segment of a route's path or one label of its
// domain: the parameter's name, the field after its colon, and its kind.
func parsePart(part string) (name, field string, k kind) {
	if !strings.HasPrefix(part, "{") || !strings.HasSuffix(part, "}") {
		return "", "", literal
	}

	name, k = part[1:len(part)-1], parameter
	if trimmed, ok := strings.CutSuffix(name, "?"); ok {
		name, k = trimmed, optional
	} else if trimmed, ok := strings.CutSuffix(name, "..."); ok {
		name, k = trimmed, wildcard
	}
	name, field, _ = strings.Cut(name, ":")

	return name, field, k
}

// addQuery adds a value to the query string, repeating a slice's items
// under key[]. A slice type with a String method, such as net.IP, is one
// value.
func addQuery(query url.Values, key string, value any) {
	list := reflect.ValueOf(value)
	if _, ok := value.(fmt.Stringer); ok || list.Kind() != reflect.Slice {
		query.Set(key, fmt.Sprint(value))
		return
	}

	for i := range list.Len() {
		query.Add(key+"[]", fmt.Sprint(list.Index(i).Interface()))
	}
}
