package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.laravel.com/web"
)

// etagLimit is the largest body that gets an ETag.
const etagLimit = 1 << 20

// CacheHeaders tells browsers and proxies how to cache a route's successful
// answers to GET and HEAD requests. A Cache-Control header that the handler
// set itself is kept.
//
//	route.Middleware(middleware.CacheHeaders{Public: true, MaxAge: time.Hour, ETag: true}).
//		Get("/pricing", pricing.Show)
type CacheHeaders struct {
	// Public lets shared caches, such as a CDN, store the response.
	Public bool
	// Private lets only the visitor's browser store the response. It wins
	// over Public.
	Private bool
	// NoCache makes caches check with the application before each reuse.
	NoCache bool
	// NoStore forbids storing the response at all.
	NoStore bool
	// MustRevalidate forbids reusing the response once it is stale.
	MustRevalidate bool
	// MaxAge is how long the response stays fresh.
	MaxAge time.Duration
	// SharedMaxAge is how long the response stays fresh in shared caches,
	// in place of MaxAge.
	SharedMaxAge time.Duration
	// Immutable promises the response won't change while it is fresh.
	Immutable bool
	// ETag adds an ETag header made from the body, and answers with an
	// empty 304 when the request's If-None-Match header already has it.
	// An ETag that the handler set itself is kept and compared instead.
	// Files and streams, and bodies over 1 MiB, get none.
	ETag bool
}

func (m CacheHeaders) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)

	status := res.Status
	if status == 0 {
		status = http.StatusOK
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead || status < 200 || status > 299 {
		return res
	}

	if control := m.control(); control != "" && res.Header.Get("Cache-Control") == "" {
		res.Header.Set("Cache-Control", control)
	}

	if !m.ETag || status != http.StatusOK || res.Body == nil {
		return res
	}

	etag := res.Header.Get("ETag")
	if etag == "" {
		if len(res.Body) > etagLimit {
			return res
		}
		sum := sha256.Sum256(res.Body)
		etag = `"` + hex.EncodeToString(sum[:16]) + `"`
		res.Header.Set("ETag", etag)
	}

	if hasETag(r.Header.Get("If-None-Match"), etag) {
		res.Status, res.Body = http.StatusNotModified, nil
		for _, name := range []string{"Content-Length", "Content-Type", "Content-Encoding"} {
			res.Header.Del(name)
		}
	}

	return res
}

// control returns the Cache-Control header's value.
func (m CacheHeaders) control() string {
	var directives []string
	add := func(set bool, directive string) {
		if set {
			directives = append(directives, directive)
		}
	}

	add(m.Private, "private")
	add(m.Public && !m.Private, "public")
	add(m.NoCache, "no-cache")
	add(m.NoStore, "no-store")
	add(m.MustRevalidate, "must-revalidate")
	add(m.MaxAge > 0, fmt.Sprintf("max-age=%d", int(m.MaxAge/time.Second)))
	add(m.SharedMaxAge > 0, fmt.Sprintf("s-maxage=%d", int(m.SharedMaxAge/time.Second)))
	add(m.Immutable, "immutable")

	return strings.Join(directives, ", ")
}

// hasETag reports whether an If-None-Match header lists etag. The header
// compares weakly, so a W/ prefix is ignored.
func hasETag(header, etag string) bool {
	etag = strings.TrimPrefix(etag, "W/")
	for tag := range strings.SplitSeq(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}

	return false
}
