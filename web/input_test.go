package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseInputLeavesBodylessDataNil(t *testing.T) {
	r := newBenchmarkRequest(http.MethodGet, "/health", nil)

	if err := r.ParseInput(); err != nil {
		t.Fatal(err)
	}
	if r.state.input.data != nil {
		t.Errorf("bodyless input data = %v, want nil", r.state.input.data)
	}
	if got := r.data(); got != nil {
		t.Errorf("data() = %v, want nil", got)
	}
}

func TestCookiesAreParsedOnFirstAccess(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Cookie", "theme=dark%20mode")
	r := &Request{Request: request, state: &state{kernel: &Kernel{}}}

	if r.state.cookiesParsed {
		t.Fatal("the request parsed cookies before they were needed")
	}
	if got := r.CookieValue("theme"); got != "dark mode" {
		t.Errorf("CookieValue(theme) = %q, want %q", got, "dark mode")
	}
	if !r.state.cookiesParsed {
		t.Error("cookies were not cached after the first access")
	}
}

func TestWithHTTPReparsesCookiesForItsOwnHeaders(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "/", nil)
	first.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	r := &Request{Request: first, state: &state{kernel: &Kernel{}}}
	if got := r.CookieValue("theme"); got != "dark" {
		t.Fatalf("CookieValue(theme) = %q, want dark", got)
	}

	second := httptest.NewRequest(http.MethodGet, "/", nil)
	second.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	if got := r.WithHTTP(second).CookieValue("theme"); got != "light" {
		t.Errorf("the wrapped request read the old Cookie header: %q", got)
	}
}

func TestWithHTTPKeepsExplicitlySetCookies(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "/", nil)
	r := &Request{Request: first, state: &state{kernel: &Kernel{}}}
	r.SetCookies([]*http.Cookie{{Name: "theme", Value: "explicit"}})

	second := httptest.NewRequest(http.MethodGet, "/", nil)
	second.AddCookie(&http.Cookie{Name: "theme", Value: "header"})
	if got := r.WithHTTP(second).CookieValue("theme"); got != "explicit" {
		t.Errorf("the wrapped request replaced explicitly set cookies: %q", got)
	}
}
