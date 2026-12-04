package middleware_test

import (
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"testing"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestCompress(t *testing.T) {
	t.Run("compresses large text responses with gzip", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("hello world ", 200))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Code != 200 {
			t.Errorf("expected 200, got %d", res.Code)
		}

		if res.Header().Get("Content-Encoding") != "gzip" {
			t.Errorf("expected gzip encoding, got %q", res.Header().Get("Content-Encoding"))
		}

		if res.Header().Get("Vary") == "" {
			t.Error("missing Vary header")
		}

		// Decompress and verify
		gr, err := gzip.NewReader(res.Body)
		if err != nil {
			t.Fatalf("failed to create gzip reader: %v", err)
		}
		defer gr.Close()

		decompressed, err := io.ReadAll(gr)
		if err != nil {
			t.Fatalf("failed to decompress: %v", err)
		}

		expected := strings.Repeat("hello world ", 200)
		if string(decompressed) != expected {
			t.Errorf("decompressed body mismatch")
		}
	})

	t.Run("compresses with deflate when requested", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("data ", 300))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "deflate")
		})

		if res.Header().Get("Content-Encoding") != "deflate" {
			t.Errorf("expected deflate encoding, got %q", res.Header().Get("Content-Encoding"))
		}

		// Decompress and verify
		zr, err := zlib.NewReader(res.Body)
		if err != nil {
			t.Fatalf("failed to create zlib reader: %v", err)
		}
		defer zr.Close()

		decompressed, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("failed to decompress: %v", err)
		}

		expected := strings.Repeat("data ", 300)
		if string(decompressed) != expected {
			t.Errorf("decompressed body mismatch")
		}
	})

	t.Run("prefers gzip over deflate when both accepted", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "deflate, gzip")
		})

		if res.Header().Get("Content-Encoding") != "gzip" {
			t.Errorf("expected gzip (preferred), got %q", res.Header().Get("Content-Encoding"))
		}
	})

	t.Run("respects quality values in Accept-Encoding", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip;q=0.5, deflate;q=0.9")
		})

		if res.Header().Get("Content-Encoding") != "deflate" {
			t.Errorf("expected deflate (higher q), got %q", res.Header().Get("Content-Encoding"))
		}
	})

	t.Run("skips compression when q=0", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip;q=0")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Errorf("should not compress when q=0, got %q", res.Header().Get("Content-Encoding"))
		}
	})

	t.Run("does not compress small responses", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text("small")).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("small response should not be compressed")
		}

		if res.Body.String() != "small" {
			t.Errorf("body should be uncompressed, got %q", res.Body.String())
		}
	})

	t.Run("respects custom minimum size", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("x", 500))).
				Middleware(middleware.Compress{MinSize: 1000})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("should not compress below custom MinSize")
		}
	})

	t.Run("does not compress non-text content types", func(t *testing.T) {
		largeData := strings.Repeat("x", 2000)
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"image/png"},
					},
					Body: []byte(largeData),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("image/png should not be compressed")
		}
	})

	t.Run("does not compress HTML by default", func(t *testing.T) {
		largeHTML := strings.Repeat("<html>", 200)
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"text/html"},
					},
					Body: []byte(largeHTML),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("HTML should not be compressed by default (BREACH protection)")
		}
	})

	t.Run("compresses HTML when explicitly enabled", func(t *testing.T) {
		largeHTML := strings.Repeat("<html>", 200)
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"text/html"},
					},
					Body: []byte(largeHTML),
				}
			}).Middleware(middleware.Compress{CompressHTML: true})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "gzip" {
			t.Error("HTML should be compressed when CompressHTML is true")
		}
	})

	t.Run("does not compress HEAD requests", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Head("/test", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{})
		})

		res := client.Head("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("HEAD requests should not be compressed")
		}
	})

	t.Run("does not compress 206 partial content responses", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 206,
					Header: http.Header{
						"Content-Type":  []string{"text/plain"},
						"Content-Range": []string{"bytes 0-999/2000"},
					},
					Body: []byte(strings.Repeat("x", 1000)),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("206 responses should not be compressed")
		}
	})

	t.Run("converts strong ETags to weak", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"text/plain"},
						"ETag":         []string{`"abc123"`},
					},
					Body: []byte(strings.Repeat("x", 2000)),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if !strings.HasPrefix(res.Header().Get("ETag"), "W/") {
			t.Errorf("strong ETag should be converted to weak, got %q", res.Header().Get("ETag"))
		}
	})

	t.Run("preserves weak ETags", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"text/plain"},
						"ETag":         []string{`W/"abc123"`},
					},
					Body: []byte(strings.Repeat("x", 2000)),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("ETag") != `W/"abc123"` {
			t.Errorf("weak ETag should be preserved, got %q", res.Header().Get("ETag"))
		}
	})

	t.Run("adds Vary: Accept-Encoding header", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		vary := res.Header().Get("Vary")
		if !strings.Contains(strings.ToLower(vary), "accept-encoding") {
			t.Errorf("Vary header should include Accept-Encoding, got %q", vary)
		}
	})

	t.Run("appends to existing Vary header", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"text/plain"},
						"Vary":         []string{"Origin"},
					},
					Body: []byte(strings.Repeat("x", 2000)),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		vary := res.Header().Get("Vary")
		if !strings.Contains(vary, "Origin") || !strings.Contains(strings.ToLower(vary), "accept-encoding") {
			t.Errorf("Vary should contain both Origin and Accept-Encoding, got %q", vary)
		}
	})

	t.Run("skips excluded paths", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/health", text(strings.Repeat("x", 2000))).
				Middleware(middleware.Compress{ExceptPaths: []string{"/health"}})
		})

		res := client.Get("/health", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("excluded paths should not be compressed")
		}
	})

	t.Run("respects ExceptContentTypes", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type": []string{"application/json"},
					},
					Body: []byte(strings.Repeat(`{"key":"value"}`, 100)),
				}
			}).Middleware(middleware.Compress{ExceptContentTypes: []string{"application/json"}})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "" {
			t.Error("excepted content types should not be compressed")
		}
	})

	t.Run("does not compress already compressed responses", func(t *testing.T) {
		client := serve(t, settings(), func(route *routing.Router) {
			route.Get("/test", func(r *web.Request) *web.Response {
				return &web.Response{
					Status: 200,
					Header: http.Header{
						"Content-Type":     []string{"text/plain"},
						"Content-Encoding": []string{"br"},
					},
					Body: []byte(strings.Repeat("x", 2000)),
				}
			}).Middleware(middleware.Compress{})
		})

		res := client.Get("/test", func(r *http.Request) {
			r.Header.Set("Accept-Encoding", "gzip")
		})

		if res.Header().Get("Content-Encoding") != "br" {
			t.Error("should preserve existing Content-Encoding")
		}
	})
}
