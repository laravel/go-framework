// Package webtest tests an application through its HTTP interface, without
// a network.
//
// A [Client] sends requests to any [http.Handler], such as the application,
// keeps the cookies it gets back, and follows redirects, as a browser does:
//
//	func TestProfile(t *testing.T) {
//		client := webtest.New(t, app)
//
//		client.Post("/login", url.Values{"email": {"taylor@laravel.com"}}).
//			AssertRedirect("/dashboard").
//			AssertSee("Welcome back")
//		client.Get("/profile").AssertOK().AssertSee("taylor@laravel.com")
//	}
//
// Each assertion reports a failure on the test and returns the response, so
// assertions chain. A failure describes the response along with what the
// assertion expected: its status, where it redirects, its body, and the
// validation errors it carries.
package webtest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.laravel.com/cookie"
	"go.laravel.com/web"
)

// A Client sends requests to a handler and remembers its cookies. It's
// safe for concurrent use, so a test may send requests at once, as a
// browser does.
type Client struct {
	t       testing.TB
	handler http.Handler
	header  http.Header
	// contexts change each request's context, in order.
	contexts []func(ctx context.Context) context.Context
	// cookies holds the plain cookies from [Client.WithCookie], escaped.
	cookies map[string]string
	// jar holds the cookies that responses set. Every client made from the
	// same [New] shares it.
	jar *jar
	// stay keeps the client from following redirects.
	stay bool
	// ip is the address requests come from, or "" for httptest's.
	ip string
}

// maxRedirects is the most redirects a client follows for one request.
const maxRedirects = 10

// New returns a client for handler that reports failures to t.
//
// The client's requests carry Sec-Fetch-Site: same-origin, as a browser's
// own form submissions do, so they pass CSRF protection. Send a different
// value with [Client.WithHeader] to test a cross-site request.
func New(t testing.TB, handler http.Handler) *Client {
	return &Client{
		t:       t,
		handler: handler,
		header:  http.Header{"Sec-Fetch-Site": {"same-origin"}},
		cookies: map[string]string{},
		jar:     &jar{cookies: map[string]string{}},
	}
}

// A jar holds the cookies that responses set, escaped, as a browser holds
// them. A browser sends requests at once, so a jar is safe for concurrent
// use.
type jar struct {
	mu      sync.Mutex
	cookies map[string]string
}

func (j *jar) all() map[string]string {
	j.mu.Lock()
	defer j.mu.Unlock()

	return maps.Clone(j.cookies)
}

func (j *jar) set(name, value string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.cookies[name] = value
}

// keep stores the cookies a response sets, and drops those it removes.
func (j *jar) keep(set []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, cookie := range set {
		if removes(cookie) {
			delete(j.cookies, cookie.Name)
		} else {
			j.cookies[cookie.Name] = cookie.Value
		}
	}
}

// NewBrowser returns a client for the same handler with an empty cookie
// jar of its own, as a second browser has, to test two visitors, or one
// user on two devices, in one test. It keeps none of c's headers or other
// settings, and the two clients never see each other's cookies:
//
//	laptop.Post("/login", form)
//	phone := laptop.NewBrowser()
//	phone.Post("/login", form)
func (c *Client) NewBrowser() *Client {
	return New(c.t, c.handler)
}

// WithHeader returns a client that sends the header with every request. It
// shares its cookies with c.
func (c *Client) WithHeader(key, value string) *Client {
	clone := *c
	clone.header = c.header.Clone()
	clone.header.Set(key, value)

	return &clone
}

// WithToken returns a client that sends token as a bearer token, in the
// Authorization header, as an API client does. It shares its cookies with
// c.
func (c *Client) WithToken(token string) *Client {
	return c.WithHeader("Authorization", "Bearer "+token)
}

// From returns a client whose requests say they came from page, a path or a
// URL, in their Referer header, as a browser's form submissions do. Use it
// to test a redirect back with [Response.AssertRedirectBack]. It shares its
// cookies with c.
func (c *Client) From(page string) *Client {
	return c.WithHeader("Referer", page)
}

// WithIP returns a client whose requests come from the IP address ip, in
// place of 192.0.2.1. Use a load balancer's address to test trusted
// proxies, or a visitor's to test Request.IP:
//
//	client.WithIP("10.0.0.1").WithHeader("X-Forwarded-For", "203.0.113.7").Get("/")
//
// It shares its cookies with c.
func (c *Client) WithIP(ip string) *Client {
	clone := *c
	clone.ip = ip

	return &clone
}

// WithoutRedirects returns a client that returns a redirect as it is, rather
// than following it, to check a response that a redirect would replace. It
// shares its cookies with c.
func (c *Client) WithoutRedirects() *Client {
	clone := *c
	clone.stay = true

	return &clone
}

// WithContext returns a client that changes each request's context with
// change, such as to add a value the application reads. It shares its
// cookies with c.
func (c *Client) WithContext(change func(ctx context.Context) context.Context) *Client {
	clone := *c
	clone.contexts = append(slices.Clip(c.contexts), change)

	return &clone
}

// WithCookie returns a client that sends the cookie with every request. The
// handler reads the value as given, whether or not its route decrypts
// cookies. The new client shares the cookies that responses set with c, so
// a session it starts carries over.
func (c *Client) WithCookie(name, value string) *Client {
	clone := *c
	clone.cookies = maps.Clone(c.cookies)
	clone.cookies[name] = cookie.Escape(value)

	return &clone
}

// SetCookie stores a cookie as a response that sets it would, so every
// client made from the same [New] sends it until a response replaces or
// removes it. Unlike [Client.WithCookie], the application's middleware
// reads the value as it reads a browser's copy, so give an encrypted
// cookie's value encrypted.
func (c *Client) SetCookie(name, value string) {
	c.jar.set(name, cookie.Escape(value))
}

// Get sends a GET request.
func (c *Client) Get(path string) *Response {
	return c.send(http.MethodGet, path, "", nil)
}

// Head sends a HEAD request.
func (c *Client) Head(path string) *Response {
	return c.send(http.MethodHead, path, "", nil)
}

// Delete sends a DELETE request.
func (c *Client) Delete(path string) *Response {
	return c.send(http.MethodDelete, path, "", nil)
}

// Post sends a form in a POST request.
func (c *Client) Post(path string, form url.Values) *Response {
	return c.form(http.MethodPost, path, form)
}

// Put sends a form in a PUT request.
func (c *Client) Put(path string, form url.Values) *Response {
	return c.form(http.MethodPut, path, form)
}

// Patch sends a form in a PATCH request.
func (c *Client) Patch(path string, form url.Values) *Response {
	return c.form(http.MethodPatch, path, form)
}

// PostJSON sends body encoded as JSON in a POST request, and asks for JSON
// back.
func (c *Client) PostJSON(path string, body any) *Response {
	return c.json(http.MethodPost, path, body)
}

// PutJSON sends body encoded as JSON in a PUT request, and asks for JSON
// back.
func (c *Client) PutJSON(path string, body any) *Response {
	return c.json(http.MethodPut, path, body)
}

// PatchJSON sends body encoded as JSON in a PATCH request, and asks for JSON
// back.
func (c *Client) PatchJSON(path string, body any) *Response {
	return c.json(http.MethodPatch, path, body)
}

// PostBody sends raw bytes with contentType in a POST request.
func (c *Client) PostBody(path, contentType string, body []byte) *Response {
	return c.send(http.MethodPost, path, contentType, bytes.NewReader(body))
}

// PutBody sends raw bytes with contentType in a PUT request.
func (c *Client) PutBody(path, contentType string, body []byte) *Response {
	return c.send(http.MethodPut, path, contentType, bytes.NewReader(body))
}

// PatchBody sends raw bytes with contentType in a PATCH request.
func (c *Client) PatchBody(path, contentType string, body []byte) *Response {
	return c.send(http.MethodPatch, path, contentType, bytes.NewReader(body))
}

// GetJSON sends a GET request that asks for JSON back.
func (c *Client) GetJSON(path string) *Response {
	return c.WithHeader("Accept", "application/json").Get(path)
}

// A File is a file to upload.
type File struct {
	// Field is the name of the form field.
	Field string
	// Name is the file's name.
	Name string
	// Content is the file's bytes.
	Content []byte
}

// Upload sends a multipart form with the given fields and files in a POST
// request.
func (c *Client) Upload(path string, fields url.Values, files ...File) *Response {
	c.t.Helper()

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, values := range fields {
		for _, value := range values {
			form.WriteField(name, value)
		}
	}
	for _, file := range files {
		part, err := form.CreateFormFile(file.Field, file.Name)
		if err != nil {
			c.t.Fatalf("webtest: adding the file %q: %v", file.Name, err)
		}
		part.Write(file.Content)
	}
	form.Close()

	return c.send(http.MethodPost, path, form.FormDataContentType(), &body)
}

func (c *Client) form(method, path string, form url.Values) *Response {
	return c.send(method, path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

func (c *Client) json(method, path string, body any) *Response {
	c.t.Helper()

	encoded, err := json.Marshal(body)
	if err != nil {
		c.t.Fatalf("webtest: encoding the body of %s %s: %v", method, path, err)
	}

	return c.WithHeader("Accept", "application/json").send(method, path, "application/json", bytes.NewReader(encoded))
}

func (c *Client) send(method, path, contentType string, body io.Reader) *Response {
	request := httptest.NewRequest(method, path, body)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	return c.Do(request)
}

// Do sends a request you built, for anything the other methods don't cover.
// The client adds its headers and cookies where the request has none of the
// same name.
//
// When the response redirects to a path on the same host, the client
// follows it as a browser does, up to 10 times, and returns the last
// response, which holds the redirects it followed. It sends a GET request,
// or a HEAD request for a HEAD, with the request's headers but not its
// body. A 307 or 308 keeps the request's method, so the client follows one
// only for a GET or a HEAD. A redirect to another host, such as a payment
// provider's, is returned as it is.
func (c *Client) Do(request *http.Request) *Response {
	c.t.Helper()

	res := c.do(request)
	for hops := 0; !c.stay; hops++ {
		method, ok := res.followWith(request)
		if !ok {
			break
		}
		if hops == maxRedirects {
			res.fail("webtest: the client followed %d redirects without reaching a page", maxRedirects)
			c.t.FailNow()
		}
		next := httptest.NewRequest(method, res.Header.Get("Location"), nil)
		next.Header = request.Header.Clone()
		for _, key := range []string{"Content-Type", "Content-Length", "Cookie"} {
			next.Header.Del(key)
		}
		followed := c.do(next)
		followed.Redirects = append(res.Redirects, res)
		res.Redirects = nil
		res, request = followed, next
	}

	return res
}

// do sends one request.
func (c *Client) do(request *http.Request) *Response {
	for key, values := range c.header {
		if _, set := request.Header[key]; !set {
			request.Header[key] = values
		}
	}
	sent := c.jar.all()
	maps.Copy(sent, c.cookies)
	var plain []string
	for name, value := range sent {
		if _, err := request.Cookie(name); err == nil {
			continue
		}

		request.AddCookie(&http.Cookie{Name: name, Value: value})
		if _, given := c.cookies[name]; given {
			plain = append(plain, name)
		}
	}

	for _, change := range c.contexts {
		request = request.WithContext(change(request.Context()))
	}
	if c.ip != "" {
		request.RemoteAddr = net.JoinHostPort(c.ip, "1234")
	}
	sentURL := *request.URL
	sentURL.Scheme, sentURL.Host = "http", request.Host
	if request.TLS != nil {
		sentURL.Scheme = "https"
	}

	var captured web.Captured
	recorder := httptest.NewRecorder()
	c.handler.ServeHTTP(recorder, web.Capture(request, &captured, plain...))

	result := recorder.Result()
	c.jar.keep(result.Cookies())

	return &Response{
		Status:   result.StatusCode,
		Header:   result.Header,
		Body:     recorder.Body.String(),
		Request:  captured.Request,
		Cause:    captured.Cause,
		Reported: captured.Reported,
		url:      &sentURL,
		referer:  request.Header.Get("Referer"),
		cookies:  result.Cookies(),
		client:   c,
		t:        c.t,
	}
}

// removes reports whether the cookie a response sets removes it from the
// browser: with Max-Age=0, or with only an Expires that has passed.
func removes(set *http.Cookie) bool {
	return set.MaxAge < 0 || set.MaxAge == 0 && !set.Expires.IsZero() && !set.Expires.After(time.Now())
}
