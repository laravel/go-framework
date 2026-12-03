package web_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.laravel.com/web"
)

func benchmarkKernelServeHTTP(b *testing.B, handler web.Handler, level slog.Level) {
	b.Helper()
	k := &web.Kernel{
		Handler: handler,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: level})),
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)

	b.ReportAllocs()
	for b.Loop() {
		k.ServeHTTP(httptest.NewRecorder(), request)
	}
}

func BenchmarkKernelServeHTTP(b *testing.B) {
	ok := func(*web.Request) *web.Response { return web.Text("ok") }

	b.Run("plain", func(b *testing.B) {
		benchmarkKernelServeHTTP(b, ok, slog.LevelInfo)
	})
	b.Run("logging", func(b *testing.B) {
		benchmarkKernelServeHTTP(b, ok, slog.LevelDebug)
	})
	b.Run("timeout", func(b *testing.B) {
		benchmarkKernelServeHTTP(b, web.Handler(ok).Within(30*time.Second, errors.New("too slow")), slog.LevelInfo)
	})
	b.Run("file", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "report.txt")
		if err := os.WriteFile(path, []byte("hello, world\n"), 0o644); err != nil {
			b.Fatal(err)
		}
		benchmarkKernelServeHTTP(b, func(*web.Request) *web.Response { return web.File(path) }, slog.LevelInfo)
	})
}

func BenchmarkRequestNegotiation(b *testing.B) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8")
	r := web.NewRequest(request)

	b.ReportAllocs()
	for b.Loop() {
		_ = r.Accepts("text/html")
		_ = r.Prefers("text/html", "application/json")
		_ = r.ExpectsJSON()
		_ = r.ExpectsJSON()
	}
}
