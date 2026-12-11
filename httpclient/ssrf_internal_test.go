package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestDenyPrivateNetworks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	ctx := context.Background()

	// 1. Without the guard, the default client reaches loopback as before.
	if _, err := (New(Options{})).Get(ctx, server.URL); err != nil {
		t.Fatalf("default client to loopback = %v, want success", err)
	}

	// 2. With the guard, the same literal IP is refused.
	if _, err := New(Options{}).DenyPrivateNetworks().Get(ctx, server.URL); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("guarded client to loopback = %v, want ErrBlockedAddress", err)
	}

	// 3. A host that resolves to loopback is refused too (resolver path).
	hostname := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	if _, err := New(Options{}).DenyPrivateNetworks().Get(ctx, hostname); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("guarded client to localhost = %v, want ErrBlockedAddress", err)
	}

	// The guarded transport disables proxies so the target's address is checked.
	guarded := New(Options{}).DenyPrivateNetworks()
	transport, ok := guarded.transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatalf("guarded transport = %T, want a direct *http.Transport", guarded.transport)
	}

	// A custom transport would replace the guarded dialer, so it is rejected.
	_, err := New(Options{}).DenyPrivateNetworks().Transport(ssrfRoundTrip(
		func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		},
	)).Get(ctx, "https://example.com")
	if err == nil || !strings.Contains(err.Error(), "Transport can't be combined with DenyPrivateNetworks") {
		t.Fatalf("Transport after DenyPrivateNetworks = %v, want a combination error", err)
	}
}

func TestDenyPrivateNetworksBlocksRedirectHops(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("reached"))
	}))
	t.Cleanup(target.Close)

	client := New(Options{}).DenyPrivateNetworks()
	guarded := client.transport

	// Answer the first hop with a redirect to loopback, then let the guarded
	// transport dial the redirect target, as a real redirect would.
	first := true
	client.transport = ssrfRoundTrip(func(req *http.Request) (*http.Response, error) {
		if first {
			first = false

			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {target.URL}},
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}

		return guarded.RoundTrip(req)
	})

	if _, err := client.Get(context.Background(), "http://example.com/start"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("redirect to loopback = %v, want ErrBlockedAddress", err)
	}
}

func TestIsBlockedAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"100.64.0.1", "169.254.169.254", "0.0.0.0", "224.0.0.1",
		"::1", "fc00::1", "fe80::1", "::ffff:10.0.0.1", "64:ff9b::a00:1",
	}
	for _, raw := range blocked {
		if !isBlockedAddr(netip.MustParseAddr(raw)) {
			t.Errorf("isBlockedAddr(%s) = false, want true", raw)
		}
	}

	allowed := []string{"8.8.8.8", "1.1.1.1", "2606:4700::1111"}
	for _, raw := range allowed {
		if isBlockedAddr(netip.MustParseAddr(raw)) {
			t.Errorf("isBlockedAddr(%s) = true, want false", raw)
		}
	}
}

// ssrfRoundTrip answers a request without a network, so a test can craft a
// redirect response.
type ssrfRoundTrip func(*http.Request) (*http.Response, error)

func (f ssrfRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
