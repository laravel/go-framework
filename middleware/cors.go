package middleware

import (
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/rs/cors"

	"go.laravel.com/web"
)

// HandleCORS answers browser CORS preflight requests and attaches
// Access-Control response headers so pages on other origins can call your
// application. Its zero value opens paths under /api/* to every origin,
// method, and header.
//
// HandleCORS runs as global middleware before routing, so preflight OPTIONS
// requests do not require explicit route definitions.
type HandleCORS struct {
	// Paths lists URL path patterns that receive CORS headers, where "*"
	// matches any characters. When empty, defaults to []string{"api/*"}.
	Paths []string
	// AllowedOrigins lists origins permitted to call the matched paths, such
	// as "https://app.example.com". An entry may contain a single wildcard,
	// such as "https://*.example.com". When both AllowedOrigins and
	// AllowedOriginPatterns are empty, every origin is allowed.
	AllowedOrigins []string
	// AllowedOriginPatterns lists regular expressions matching additional
	// allowed origins, such as per-branch preview deployments. Anchor each
	// pattern with ^ and $ because matching uses [regexp.Regexp.MatchString]:
	//
	//	regexp.MustCompile(`^https://pr-\d+\.preview\.example\.com$`)
	AllowedOriginPatterns []*regexp.Regexp
	// AllowedMethods lists the HTTP methods permitted for cross-origin
	// requests. When empty, all standard HTTP methods are allowed.
	AllowedMethods []string
	// AllowedHeaders lists the request headers permitted from other origins.
	// When empty, every header is allowed.
	AllowedHeaders []string
	// ExposedHeaders lists response headers that browser scripts are allowed
	// to read.
	ExposedHeaders []string
	// MaxAge sets how long browsers may cache a preflight response.
	MaxAge time.Duration
	// AllowCredentials permits cross-origin requests to include cookies and
	// HTTP authentication credentials.
	AllowCredentials bool
}

// Handle responds to CORS preflight requests and attaches Access-Control
// headers for requests matching m.Paths.
func (m HandleCORS) Handle(r *web.Request, next web.Next) *web.Response {
	paths := m.Paths
	if len(paths) == 0 {
		paths = []string{"api/*"}
	}
	if !r.Is(paths...) {
		return next(r)
	}

	return web.WrapMiddleware(cors.New(m.options()).Handler).Handle(r, next)
}

func (m HandleCORS) options() cors.Options {
	options := cors.Options{
		AllowedOrigins:   m.AllowedOrigins,
		AllowedMethods:   m.AllowedMethods,
		AllowedHeaders:   m.AllowedHeaders,
		ExposedHeaders:   m.ExposedHeaders,
		MaxAge:           int(m.MaxAge / time.Second),
		AllowCredentials: m.AllowCredentials,
	}

	if len(options.AllowedMethods) == 0 {
		options.AllowedMethods = []string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
			http.MethodPatch, http.MethodDelete, http.MethodOptions,
		}
	}
	if len(options.AllowedHeaders) == 0 {
		options.AllowedHeaders = []string{"*"}
	}

	// Browsers refuse a credentialed response whose allowed origin is *, so
	// every origin is allowed by name instead.
	everyOrigin := len(m.AllowedOrigins)+len(m.AllowedOriginPatterns) == 0 || slices.Contains(m.AllowedOrigins, "*")
	switch {
	case everyOrigin && m.AllowCredentials:
		options.AllowOriginFunc = func(string) bool { return true }
	case !everyOrigin && len(m.AllowedOriginPatterns) > 0:
		named := cors.New(cors.Options{AllowedOrigins: m.AllowedOrigins})
		options.AllowOriginVaryRequestFunc = func(r *http.Request, origin string) (bool, []string) {
			matches := func(pattern *regexp.Regexp) bool { return pattern.MatchString(origin) }

			return len(m.AllowedOrigins) > 0 && named.OriginAllowed(r) || slices.ContainsFunc(m.AllowedOriginPatterns, matches), nil
		}
	}

	return options
}
