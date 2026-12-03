package wayfinder

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.laravel.com/web"

	"go.laravel.com/internal/wayfinder/source"
)

// anyMethod is what a route that answers every method lists, as Laravel's
// Router::$verbs does.
var anyMethod = []string{"get", "head", "post", "put", "patch", "delete", "options", "query"}

// placeholder matches a parameter in a URI or domain, such as {post},
// {page?}, {path...}, or {post:slug}.
var placeholder = regexp.MustCompile(`\{([^}?.:]+)(\?|\.\.\.)?(?::([^}]+))?\}`)

// Convert describes routes as PHP Wayfinder's Route class does. appURL's
// path prefixes every URI, and module is the application's source, which
// @see paths are relative to. Handlers marked //wayfinder:ignore are left
// out.
func Convert(routes []web.Route, appURL string, module *source.Module) []Route {
	prefix, port := urlPath(appURL), urlPort(appURL)

	// Laravel's RouteCollection lists routes with a domain before the rest.
	var withDomain, without []Route
	for _, route := range routes {
		if route.Name == "" && strings.HasSuffix(route.URI, "{fallback...}") {
			continue
		}
		converted, ok := convertRoute(route, prefix, port, module)
		switch {
		case !ok:
		case route.Domain != "":
			withDomain = append(withDomain, converted)
		default:
			without = append(without, converted)
		}
	}

	return append(withDomain, without...)
}

func convertRoute(route web.Route, prefix, port string, module *source.Module) (Route, bool) {
	handler := source.Handler{Path: "[unknown]"}
	if route.Handler != "" && !route.Standard {
		handler = module.Handler(route.Handler)
	}
	if handler.Ignored {
		return Route{}, false
	}

	converted := Route{
		Controller: `\Closure`,
		See:        route.Handler,
		Method:     "__invoke",
		Path:       handler.Path,
		Line:       handler.Line,
		URI:        uri(route, prefix, port),
		Verbs:      verbs(route.Methods),
		Parameters: parameters(route, handler.Bindings),
	}
	if name := route.Name; !strings.HasSuffix(name, ".") {
		converted.Name = name
	}

	namespace, function, ok := action(route.Handler)
	if route.Standard || !ok {
		return converted, true
	}
	converted.Controller = route.Handler
	converted.HasController = true
	converted.Namespace = namespace
	converted.Method = lowerCamel(function)

	return converted, true
}

// action returns the dotted namespace and function of a named handler, such
// as app.handlers.users and Show for app/handlers/users.Show. Function
// literals, redirects, views, and standard handlers have no action.
func action(handler string) (namespace, function string, ok bool) {
	name, ok := source.ParseName(handler)
	if !ok || len(name.Literals) > 0 || !isExported(name.Function) {
		return "", "", false
	}

	segments := strings.Split(name.ImportPath, "/")
	if name.Receiver != "" {
		segments = append(segments, name.Receiver)
	}
	for i, segment := range segments {
		segments[i] = strings.ReplaceAll(segment, ".", "_")
	}

	return strings.Join(segments, "."), name.Function, true
}

func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)

	return unicode.IsUpper(r)
}

// lowerCamel turns an exported Go name into a JavaScript one: Show becomes
// show, a leading acronym such as HTML in HTMLPage becomes html, and URLs
// becomes urls.
func lowerCamel(name string) string {
	runes := []rune(name)
	upper := 0
	for upper < len(runes) && unicode.IsUpper(runes[upper]) {
		upper++
	}
	if upper > 1 && upper < len(runes) && string(runes[upper:]) != "s" {
		upper--
	}
	for i := range upper {
		runes[i] = unicode.ToLower(runes[i])
	}

	return string(runes)
}

// verbs lowercases a route's methods. The router inserts HEAD right after
// GET, and Laravel appends it last, so a HEAD there moves to the end. That
// also moves a HEAD listed there explicitly, which Laravel would keep.
func verbs(methods []string) []Verb {
	if len(methods) == 0 {
		return toVerbs(anyMethod)
	}
	lowered := make([]string, 0, len(methods))
	for _, method := range methods {
		lowered = append(lowered, strings.ToLower(method))
	}
	if get := slices.Index(lowered, "get"); get >= 0 && get+1 < len(lowered) && lowered[get+1] == "head" {
		lowered = append(slices.Delete(lowered, get+1, get+2), "head")
	}

	return toVerbs(lowered)
}

func toVerbs(methods []string) []Verb {
	verbs := make([]Verb, len(methods))
	for i, method := range methods {
		verbs[i] = NewVerb(method)
	}

	return verbs
}

// uri returns the route's URI as PHP Wayfinder writes it: the APP_URL path
// before it, its domain and APP_URL's port before that, and each parameter
// as {name} or {name?}.
func uri(route web.Route, prefix, port string) string {
	path := route.URI
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if prefix != "" {
		path = prefix + "/" + strings.TrimLeft(path, "/")
	}
	if domain := route.Domain; domain != "" {
		if port != "" && !strings.Contains(domain, ":") {
			domain += ":" + port
		}
		path = "//" + domain + path
	}
	path = placeholder.ReplaceAllStringFunc(path, func(match string) string {
		parts := placeholder.FindStringSubmatch(match)
		if parts[2] == "?" {
			return "{" + parts[1] + "?}"
		}

		return "{" + parts[1] + "}"
	})
	if path != "/" {
		path = strings.TrimRight(path, "/")
	}

	return path
}

// urlPath returns the path of APP_URL without its slashes, or "" for none.
func urlPath(appURL string) string {
	parsed := parseAppURL(appURL)
	if parsed == nil {
		return ""
	}
	path := strings.Trim(parsed.Path, "/")
	if path == "" {
		return ""
	}

	return "/" + path
}

// urlPort returns APP_URL's port, which Ranger adds to a route's domain
// when the domain names none, or "".
func urlPort(appURL string) string {
	parsed := parseAppURL(appURL)
	if parsed == nil {
		return ""
	}

	return parsed.Port()
}

func parseAppURL(appURL string) *url.URL {
	if strings.HasPrefix(appURL, "//") {
		appURL = "http:" + appURL
	}
	parsed, err := url.Parse(appURL)
	if err != nil {
		return nil
	}

	return parsed
}

func parameters(route web.Route, bindings map[string]source.Binding) []Parameter {
	var params []Parameter
	for _, match := range placeholder.FindAllStringSubmatch(route.Domain+route.URI, -1) {
		param := Parameter{
			Name:        match[1],
			Optional:    match[2] == "?",
			Key:         match[3],
			Placeholder: "{" + match[1] + "}",
			Types:       []string{"string", "number"},
		}
		if param.Optional {
			param.Placeholder = "{" + match[1] + "?}"
		}
		if binding, ok := bindings[param.Name]; ok {
			if param.Key == "" {
				param.Key = binding.Key
			}
			if columnType, ok := binding.Columns[param.Key]; ok {
				param.Types = []string{columnType}
			}
		}
		param.KeyTypes = param.Types
		params = append(params, param)
	}

	return params
}

// Ignore returns routes without those whose name matches one of names or
// whose URI matches one of urls, as Laravel Ranger filters them. In a
// pattern, * matches anything, as in Laravel's Str::is, so admin.* leaves
// out every admin route. A URI is matched as Laravel's uri() returns it,
// without its domain or leading slash, such as posts/{post}.
func Ignore(routes []web.Route, names, urls []string) []web.Route {
	if len(names)+len(urls) == 0 {
		return routes
	}
	nameRe, urlRe := patterns(names), patterns(urls)

	return slices.DeleteFunc(slices.Clone(routes), func(r web.Route) bool {
		uri := strings.TrimPrefix(r.URI, "/")
		if uri == "" {
			uri = "/"
		}

		return r.Name != "" && nameRe != nil && nameRe.MatchString(r.Name) || urlRe != nil && urlRe.MatchString(uri)
	})
}

// patterns compiles Str::is patterns into one anchored expression.
func patterns(list []string) *regexp.Regexp {
	if len(list) == 0 {
		return nil
	}
	alts := make([]string, len(list))
	for i, p := range list {
		alts[i] = strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*")
	}

	return regexp.MustCompile(`^(?:` + strings.Join(alts, "|") + `)$`)
}
