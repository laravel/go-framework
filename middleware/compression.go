package middleware

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/web"
)

// Compress compresses HTTP response bodies using gzip or deflate based
// on the client's Accept-Encoding header. Its zero value compresses responses
// with gzip at the default level for compressible content types.
//
//	route.Middleware(middleware.Compress{}).Group(func(route *routing.Router) {
//		route.Get("/api/large-data", data.Index)
//	})
//
// Only responses with compressible content types (text/*, application/json,
// application/javascript, etc.) are compressed. Binary formats like images and
// videos are skipped. Small responses (< 1KB by default) are not compressed as
// the overhead outweighs the benefit.
//
// SECURITY WARNING: Compressing HTML pages that contain both CSRF tokens and
// user-controlled content may expose the application to BREACH attacks. By default,
// text/html is excluded from compression. Set CompressHTML: true to enable HTML
// compression if you have mitigations in place (random CSRF token length, rate
// limiting, same-site cookies).
type Compress struct {
	// Level sets the compression level from 1 (fastest) to 9 (best compression).
	// When zero, defaults to 6 (balanced). Use -1 for default compression level.
	Level int
	// MinSize sets the minimum response size in bytes to compress. Smaller
	// responses are sent uncompressed. When zero, defaults to 1024 (1KB).
	MinSize int
	// ExceptPaths lists URL path patterns to skip compression.
	ExceptPaths []string
	// ExceptContentTypes lists content types to never compress, such as
	// "image/png" or "application/pdf".
	ExceptContentTypes []string
	// CompressHTML enables compression of text/html responses. Disabled by
	// default due to BREACH vulnerability risks. Only enable if you have
	// mitigations in place.
	CompressHTML bool
}

// Handle compresses the response if appropriate, then calls next.
func (m Compress) Handle(r *web.Request, next web.Next) *web.Response {
	// Skip excluded paths
	if len(m.ExceptPaths) > 0 && r.Is(m.ExceptPaths...) {
		return next(r)
	}

	// Skip HEAD requests - no body to compress
	if r.Method == "HEAD" {
		return next(r)
	}

	// Check if client accepts compression
	encoding := selectEncoding(r.Header.Get("Accept-Encoding"))
	if encoding == "" {
		return next(r)
	}

	// Get response
	res := next(r)

	// Don't compress if already compressed
	if res.Header.Get("Content-Encoding") != "" {
		return res
	}

	// Don't compress partial content (206 responses)
	if res.Status == http.StatusPartialContent || res.Header.Get("Content-Range") != "" {
		return res
	}

	// Check content type
	contentType := res.Header.Get("Content-Type")
	if contentType == "" && res.Body != nil {
		contentType = http.DetectContentType(res.Body)
	}

	if !m.shouldCompress(contentType) {
		return res
	}

	// Check minimum size
	minSize := m.MinSize
	if minSize == 0 {
		minSize = 1024 // 1KB default
	}

	if res.Body == nil || len(res.Body) < minSize {
		return res
	}

	// Validate compression level
	level := m.Level
	if level == 0 {
		level = 6 // Default balanced compression
	}
	if level < -1 || level > 9 {
		level = 6 // Fall back to default for invalid levels
	}

	// Compress the body
	var compressed bytes.Buffer
	var writer io.WriteCloser
	var err error

	switch encoding {
	case "gzip":
		writer, err = gzip.NewWriterLevel(&compressed, level)
	case "deflate":
		writer, err = zlib.NewWriter(&compressed)
	default:
		return res
	}

	if err != nil {
		// If we can't create a writer, return uncompressed
		return res
	}

	_, writeErr := writer.Write(res.Body)
	closeErr := writer.Close()

	if writeErr != nil || closeErr != nil {
		// If compression fails, return uncompressed
		return res
	}

	// Update response
	res.Body = compressed.Bytes()

	// Initialize Header map if nil
	if res.Header == nil {
		res.Header = make(http.Header)
	}

	res.Header.Set("Content-Encoding", encoding)
	res.Header.Del("Content-Length") // Will be recalculated

	// Add Vary header to indicate response varies by Accept-Encoding
	if vary := res.Header.Get("Vary"); vary == "" {
		res.Header.Set("Vary", "Accept-Encoding")
	} else if !strings.Contains(strings.ToLower(vary), "accept-encoding") {
		res.Header.Set("Vary", vary+", Accept-Encoding")
	}

	// Convert strong ETags to weak since body changed
	if etag := res.Header.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		res.Header.Set("ETag", "W/"+etag)
	}

	return res
}

// shouldCompress returns true if the content type should be compressed.
func (m Compress) shouldCompress(contentType string) bool {
	// Extract base content type (before semicolon)
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "" {
		return false
	}

	// Check exception list
	for _, except := range m.ExceptContentTypes {
		if mediaType == except {
			return false
		}
	}

	// Don't compress HTML by default due to BREACH vulnerability
	if mediaType == "text/html" && !m.CompressHTML {
		return false
	}

	// Compressible types
	compressible := []string{
		"text/",
		"application/json",
		"application/javascript",
		"application/xml",
		"application/x-javascript",
		"application/xhtml+xml",
		"application/rss+xml",
		"application/atom+xml",
		"image/svg+xml",
	}

	for _, prefix := range compressible {
		if strings.HasPrefix(mediaType, prefix) {
			return true
		}
	}

	return false
}

// selectEncoding parses Accept-Encoding header and returns the best supported encoding.
// It properly handles quality values (q=0 means not acceptable) and prioritizes gzip over deflate.
func selectEncoding(acceptEncoding string) string {
	if acceptEncoding == "" {
		return ""
	}

	type encoding struct {
		name string
		q    float64
	}

	var encodings []encoding

	// Parse Accept-Encoding header
	parts := strings.Split(acceptEncoding, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		// Split encoding and quality value
		tokens := strings.Split(part, ";")
		name := strings.TrimSpace(tokens[0])
		q := 1.0

		// Parse quality value if present
		for _, token := range tokens[1:] {
			token = strings.TrimSpace(token)
			if strings.HasPrefix(token, "q=") {
				if qval, err := strconv.ParseFloat(token[2:], 64); err == nil {
					q = qval
				}
			}
		}

		// Skip if quality is 0 (not acceptable)
		if q == 0 {
			continue
		}

		// Only consider exact matches for gzip and deflate (not x-gzip, etc)
		if name == "gzip" || name == "deflate" {
			encodings = append(encodings, encoding{name: name, q: q})
		}
	}

	// Find best encoding (prefer gzip if qualities are equal)
	var best string
	var bestQ float64

	for _, enc := range encodings {
		if enc.q > bestQ || (enc.q == bestQ && enc.name == "gzip" && best == "deflate") {
			best = enc.name
			bestQ = enc.q
		}
	}

	return best
}
