package middleware

import (
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/rs/cors"

	"go.laravel.com/web"
)

// HandleCORS lets pages on other origins call the application, by answering
// browsers' preflight requests and adding the Access-Control headers to
// responses. Its zero value opens the paths under /api to every origin,
// method, and header.
//
// It runs before routing, so a preflight request needs no route.
type HandleCORS struct {
	// Paths are the paths that other origins may call, where * stands for
	// any text. Empty means "api/*".
	Paths []string
	// AllowedOrigins are the origins that may call, such as
	// "https://app.example.com". An origin may hold one *, as in
	// "https://*.example.com". Empty, with no AllowedOriginPatterns, means
	// every origin.
	AllowedOrigins []string
	// AllowedOriginPatterns match the other origins that may call, such as
	// each pull request's preview. An origin passes when a pattern's
	// MatchString does, so anchor a pattern with ^ and $:
	//
	//	regexp.MustCompile(`^https://pr-\d+\.preview\.example\.com$`)
	AllowedOriginPatterns []*regexp.Regexp
	// AllowedMethods are the methods that other origins may use. Empty
	// means every method.
	AllowedMethods []string
	// AllowedHeaders are the request headers that other origins may send.
	// Empty means every header.
	AllowedHeaders []string
	// ExposedHeaders are the response headers that scripts may read.
	ExposedHeaders []string
	// MaxAge is how long a browser may remember a preflight's answer.
	MaxAge time.Duration
	// AllowCredentials lets other origins send the visitor's cookies.
	AllowCredentials bool
}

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
