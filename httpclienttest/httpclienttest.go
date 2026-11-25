// Package httpclienttest answers an application's outgoing HTTP requests
// with fakes, and records them, so a test never reaches the network. Install
// a [Fake] on the test's client with [New]:
//
//	func TestShowsAGitHubProfile(t *testing.T) {
//		client := laraveltest.New(t, bootstrap.Options())
//		github := httpclienttest.New(client).
//			Respond("api.github.com/users/*", httpclienttest.JSON(map[string]any{"login": "taylorotwell"}))
//
//		client.Get("/profile").AssertOK().AssertSee("taylorotwell")
//
//		github.AssertSent(func(req *httpclienttest.Request) bool {
//			return req.URL == "https://api.github.com/users/taylorotwell"
//		})
//	}
//
// Each application has its own fake, so tests that run in parallel never
// share one.
package httpclienttest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/httpclient"
	"go.laravel.com/internal/fake"
)

// A Fake answers an application's requests in place of the network, and
// records each one. Every request gets an empty 200 unless a pattern given
// to [Fake.Respond] matches its URL. It's safe for concurrent use.
type Fake struct {
	t testing.TB

	mu       sync.Mutex
	patterns []pattern
	allowed  []*regexp.Regexp
	prevent  bool
	sent     []Record
}

// A Record is a request the application sent, and the fake response it
// got, or nil when it got none.
type Record struct {
	Request  *Request
	Response *httpclient.Response
}

type pattern struct {
	match  *regexp.Regexp
	answer Answer
}

// New returns a fake that fails t when an assertion fails.
func New(client interface{ Context() context.Context }) *Fake {
	f := &Fake{}
	f.t = fake.Install(client, "httpclienttest.New", "give that fake a pattern for each API with Respond, as in httpclienttest.New(client).Respond(\"api.github.com/*\", ...).Respond(\"api.stripe.com/*\", ...)", func(app interface{ HTTP() *httpclient.Client }) bool {
		return app.HTTP().Fake(f)
	})

	return f
}

// Respond answers requests whose URL matches pattern with answer. A
// pattern may match anywhere in the URL, and * matches anything, so
// github.com/* matches https://api.github.com/user. A pattern matches the
// URL as sent or with its escapes decoded, so customers/vip@example.com
// matches a request to customers/vip%40example.com. The first pattern that
// matches a request answers it:
//
//	fake.Respond("api.github.com/users/*", httpclienttest.JSON(user)).
//		Respond("api.stripe.com/*", httpclienttest.JSON(declined).WithStatus(402)).
//		Respond("example.com/health", httpclienttest.Status(503)).
//		Respond("*", httpclienttest.Text("Hello World"))
func (f *Fake) Respond(urlPattern string, answer Answer) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patterns = append(f.patterns, pattern{match: compile(urlPattern), answer: answer})

	return f
}

// PreventStrayRequests fails each request that no pattern matches with
// [httpclient.ErrNotFaked], in place of giving it an empty 200.
func (f *Fake) PreventStrayRequests() *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prevent = true

	return f
}

// AllowStrayRequests lets requests that no pattern matches reach the
// network when their URL matches one of these patterns, such as a server
// the test starts.
func (f *Fake) AllowStrayRequests(urlPatterns ...string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range urlPatterns {
		f.allowed = append(f.allowed, compile(p))
	}

	return f
}

// Transport returns the transport the application sends its requests
// with: f, which sends the requests it lets reach the network with next.
func (f *Fake) Transport(next http.RoundTripper) http.RoundTripper {
	return roundTripper(func(req *http.Request) (*http.Response, error) {
		return f.roundTrip(req, next)
	})
}

type roundTripper func(req *http.Request) (*http.Response, error)

func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt(req)
}

func (f *Fake) roundTrip(req *http.Request, next http.RoundTripper) (*http.Response, error) {
	sent, err := snapshot(req)
	if err != nil {
		closeBody(req)
		return nil, err
	}

	f.mu.Lock()
	var answer Answer
	for _, p := range f.patterns {
		if matches(p.match, sent.URL) {
			answer = p.answer
			break
		}
	}
	allowed := false
	for _, p := range f.allowed {
		allowed = allowed || matches(p, sent.URL)
	}
	prevent := f.prevent
	f.mu.Unlock()

	if answer == nil && allowed {
		f.record(sent, nil)
		return next.RoundTrip(req)
	}
	// A transport closes the body of each request it answers, which stops a multipart form's writer...
	closeBody(req)
	switch {
	case answer == nil && prevent:
		return nil, fmt.Errorf("%w: no fake matches %s %s, and stray requests are prevented: fake it with Respond, or let it reach the network with AllowStrayRequests", httpclient.ErrNotFaked, sent.Method, sent.URL)
	case answer == nil:
		answer = Status(http.StatusOK)
	}

	// The answer may call back into the fake, so it runs without the lock...
	response, err := answer.answer(sent)
	if err != nil {
		f.record(sent, nil)
		return nil, err
	}
	f.record(sent, &httpclient.Response{Status: response.status, Header: response.header.Clone(), Body: response.body, URL: req.URL})

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", response.status, http.StatusText(response.status)),
		StatusCode:    response.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        response.header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(response.body)),
		ContentLength: int64(len(response.body)),
		Request:       req,
	}, nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

func (f *Fake) record(req *Request, res *httpclient.Response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, Record{Request: req, Response: res})
}

// Sent returns the requests the application sent, in order, including
// each retry and the requests that got no response.
func (f *Fake) Sent() []*Request {
	var sent []*Request
	for _, record := range f.Recorded() {
		sent = append(sent, record.Request)
	}

	return sent
}

// Recorded returns the requests the application sent, in order, each with
// the fake response it got. A request that failed, or that reached the
// network, has a nil Response.
func (f *Fake) Recorded() []Record {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]Record(nil), f.sent...)
}

// AssertSent fails the test unless a request that match accepts was sent:
//
//	fake.AssertSent(func(req *httpclienttest.Request) bool {
//		return req.Method == http.MethodPost &&
//			req.URL == "https://example.com/users" &&
//			req.HasHeader("X-Tenant", "acme") &&
//			req.Data()["name"] == "Taylor"
//	})
func (f *Fake) AssertSent(match func(req *Request) bool) {
	f.t.Helper()
	sent := f.Sent()
	for _, req := range sent {
		if match(req) {
			return
		}
	}

	f.t.Errorf("httpclienttest: expected a matching request to be sent, but none was. Sent:\n%s", describe(sent))
}

// AssertNotSent fails the test when a request that match accepts was sent.
func (f *Fake) AssertNotSent(match func(req *Request) bool) {
	f.t.Helper()
	sent := f.Sent()
	for _, req := range sent {
		if match(req) {
			f.t.Errorf("httpclienttest: expected no matching request to be sent, but %s %s was. Sent:\n%s", req.Method, req.URL, describe(sent))
			return
		}
	}
}

// AssertSentCount fails the test unless exactly count requests were sent,
// counting each retry.
func (f *Fake) AssertSentCount(count int) {
	f.t.Helper()
	if sent := f.Sent(); len(sent) != count {
		f.t.Errorf("httpclienttest: expected %d requests to be sent, but %d were. Sent:\n%s", count, len(sent), describe(sent))
	}
}

// AssertNothingSent fails the test when any request was sent.
func (f *Fake) AssertNothingSent() {
	f.t.Helper()
	if sent := f.Sent(); len(sent) > 0 {
		f.t.Errorf("httpclienttest: expected no requests to be sent, but %d were. Sent:\n%s", len(sent), describe(sent))
	}
}

func describe(sent []*Request) string {
	if len(sent) == 0 {
		return "  (nothing)"
	}

	var lines []string
	for _, req := range sent {
		lines = append(lines, "  "+req.Method+" "+req.URL)
	}

	return strings.Join(lines, "\n")
}

// compile returns a pattern that matches anywhere in a URL, where *
// matches anything.
func compile(urlPattern string) *regexp.Regexp {
	parts := strings.Split(strings.TrimLeft(urlPattern, "*"), "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}

	return regexp.MustCompile("^.*" + strings.Join(parts, ".*") + "$")
}

// matches reports whether pattern matches rawURL, as sent or with its
// escapes decoded, with or without a trailing slash.
func matches(pattern *regexp.Regexp, rawURL string) bool {
	urls := []string{rawURL}
	if decoded, err := url.PathUnescape(rawURL); err == nil && decoded != rawURL {
		urls = append(urls, decoded)
	}
	for _, u := range urls {
		trimmed, slash := strings.CutSuffix(u, "/")
		if pattern.MatchString(u) || slash && pattern.MatchString(trimmed) {
			return true
		}
	}

	return false
}

// A Request is a request as the application sent it: its final URL,
// headers, body, and files.
type Request struct {
	// Method is the request's method, such as GET.
	Method string
	// URL is the full URL, with the base URL and query string.
	URL string
	// Header is every header, including the client's User-Agent.
	Header http.Header
	// Body is the raw body: empty when there was none, and for a multipart
	// form, whose fields are in Data and files in Files.
	Body []byte
	// Files are the files attached to a multipart form, in order.
	Files []File

	fields url.Values
}

// A File is a file attached to a request.
type File struct {
	// Field is the form field it was attached under.
	Field string
	// Name is the file name sent with it.
	Name string
	// ContentType is its content type.
	ContentType string
	// Contents are its contents.
	Contents []byte
}

// HasHeader reports whether the header was sent with exactly this value.
func (r *Request) HasHeader(name, value string) bool {
	for _, sent := range r.Header.Values(name) {
		if sent == value {
			return true
		}
	}

	return false
}

// JSON decodes the body as JSON into dst.
func (r *Request) JSON(dst any) error {
	return json.Unmarshal(r.Body, dst)
}

// Data returns a JSON object body, or a form's fields, for quick checks:
// req.Data()["name"] == "Taylor". A form field's value is its first value,
// as a string. It's nil when the body is neither.
func (r *Request) Data() map[string]any {
	fields := r.fields
	if fields == nil && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		fields, _ = url.ParseQuery(string(r.Body))
	}
	if fields == nil {
		var data map[string]any
		_ = json.Unmarshal(r.Body, &data)
		return data
	}

	data := make(map[string]any, len(fields))
	for key := range fields {
		data[key] = fields.Get(key)
	}

	return data
}

// HasFile reports whether a file was attached under this form field, with
// this file name.
func (r *Request) HasFile(field, name string) bool {
	for _, file := range r.Files {
		if file.Field == field && file.Name == name {
			return true
		}
	}

	return false
}

// snapshot reads the request as it's sent, for the fake to answer and
// record. It reads a copy of the body, so the request may still be sent.
func snapshot(req *http.Request) (*Request, error) {
	sent := &Request{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone()}
	body := req.Body
	if req.GetBody != nil {
		var err error
		if body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	if body == nil {
		return sent, nil
	}
	defer body.Close()

	mediaType, params, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if mediaType != "multipart/form-data" {
		var err error
		sent.Body, err = io.ReadAll(body)
		return sent, err
	}

	sent.fields = url.Values{}
	form := multipart.NewReader(body, params["boundary"])
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			return sent, nil
		}
		if err != nil {
			return nil, err
		}
		contents, err := io.ReadAll(part)
		if err != nil {
			return nil, err
		}
		if part.FileName() == "" {
			sent.fields.Add(part.FormName(), string(contents))
			continue
		}
		sent.Files = append(sent.Files, File{Field: part.FormName(), Name: part.FileName(), ContentType: part.Header.Get("Content-Type"), Contents: contents})
	}
}
