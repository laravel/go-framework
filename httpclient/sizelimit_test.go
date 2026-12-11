package httpclient_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.laravel.com/httpclient"
	"go.laravel.com/storage"
)

func TestMaxResponseSizeBuffered(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 64))
	}))
	t.Cleanup(server.Close)

	ctx := context.Background()

	// A body under the limit arrives whole.
	res, err := httpclient.New(httpclient.Options{}).MaxResponseSize(128).Get(ctx, server.URL)
	if err != nil {
		t.Fatalf("Get under the limit = %v", err)
	}
	if len(res.Body) != 64 {
		t.Fatalf("body length = %d, want 64", len(res.Body))
	}

	// A body over the limit fails with the shared sentinel.
	if _, err := (httpclient.New(httpclient.Options{}).MaxResponseSize(16).Get(ctx, server.URL)); !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("Get over the limit = %v, want ErrTooLarge", err)
	}

	// Without a limit the client behaves as before.
	full, err := httpclient.New(httpclient.Options{}).Get(ctx, server.URL)
	if err != nil {
		t.Fatalf("Get without a limit = %v", err)
	}
	if len(full.Body) != 64 {
		t.Fatalf("unlimited body length = %d, want 64", len(full.Body))
	}
}

func TestMaxResponseSizeFailsOnContentLengthBeforeReading(t *testing.T) {
	var reads atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{},
			ContentLength: 100,
			Body:          &countingBody{Reader: strings.NewReader(strings.Repeat("a", 100)), reads: &reads},
			Request:       req,
		}, nil
	})

	_, err := httpclient.New(httpclient.Options{}).MaxResponseSize(10).Transport(transport).Get(context.Background(), "http://example.com/file")
	if !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("Get with an oversized Content-Length = %v, want ErrTooLarge", err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("body was read %d times before the size check", n)
	}
}

func TestMaxResponseSizeWithoutContentLength(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{},
			ContentLength: -1,
			Body:          io.NopCloser(strings.NewReader(strings.Repeat("a", 64))),
			Request:       req,
		}, nil
	})

	// A chunked body without a Content-Length is still stopped at the limit.
	_, err := httpclient.New(httpclient.Options{}).MaxResponseSize(16).Transport(transport).Get(context.Background(), "http://example.com/file")
	if !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("Get of an oversized chunked body = %v, want ErrTooLarge", err)
	}
}

func TestMaxResponseSizeAppliesToStreamedBodies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		for range 8 {
			_, _ = w.Write(bytes.Repeat([]byte("a"), 8))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	t.Cleanup(server.Close)

	res, err := httpclient.New(httpclient.Options{}).MaxResponseSize(16).Stream(context.Background(), http.MethodGet, server.URL)
	if err != nil {
		t.Fatalf("Stream = %v", err)
	}
	defer res.Body.Close()

	if _, err := io.ReadAll(res.Body); !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("reading a streamed body over the limit = %v, want ErrTooLarge", err)
	}
}

// roundTripFunc lets a test answer a request without a network or a server.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// countingBody records how many times a response body is read.
type countingBody struct {
	*strings.Reader
	reads *atomic.Int32
}

func (b *countingBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	return b.Reader.Read(p)
}

func (b *countingBody) Close() error { return nil }
