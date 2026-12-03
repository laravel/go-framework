package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newBenchmarkRequest(method, target string, body io.Reader) *Request {
	request := httptest.NewRequest(method, target, body)

	return &Request{Request: request, state: &state{
		kernel:  &Kernel{},
		cleanup: &cleanup{},
		limits:  &Limits{Body: 2 << 20, Uploads: 16 << 20, Fields: 1000, Files: 20},
	}}
}

func BenchmarkParseInputBodyless(b *testing.B) {
	r := newBenchmarkRequest(http.MethodGet, "/health", nil)

	b.ReportAllocs()
	for b.Loop() {
		r.state.input = input{}
		if err := r.ParseInput(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkKernelRequest(b *testing.B) {
	k := &Kernel{}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(RequestIDHeader, "bench")
	request.Header.Set("Cookie", "session=abc123; theme=dark")

	b.ReportAllocs()
	for b.Loop() {
		_ = k.request(request)
	}
}

func BenchmarkIsReasonableID(b *testing.B) {
	const id = "01HZ6Y8F4M2X3Q9V7K5N1P0R8T"

	b.ReportAllocs()
	for b.Loop() {
		_ = isReasonableID(id)
	}
}
