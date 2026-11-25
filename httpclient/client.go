// Package httpclient sends requests to other services' APIs, such as
// GitHub's or a payment provider's, and lets tests fake them.
//
// Send a request with a verb, or chain options first. The request is sent
// with the client of the application that ctx carries, so a handler passes
// r, and a job, listener, or command passes its ctx:
//
//	res, err := httpclient.Get(r, "https://api.github.com/users/taylorotwell")
//	res, err := httpclient.Token(token).AcceptJSON().EnsureSuccessful().Get(ctx, "https://api.github.com/user")
//
// A [Client] never changes: each option returns a new client, so a client
// configured for one API is a template that every request to it starts
// from. httpclienttest fakes the application's requests in tests, wherever
// a client was started.
package httpclient

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// A Client sends HTTP requests. The package's functions, such as [BaseURL]
// and [Get], start one that sends with the client of the application that
// each request's ctx carries, after its own options. Its options return a
// new client and leave this one as it is, so a client may be shared between
// goroutines and kept as a template, such as in a service:
//
//	github := httpclient.BaseURL("https://api.github.com").Token(token).AcceptJSON()
//
//	user, err := github.Get(ctx, "/user")
//	repos, err := github.Get(ctx, "/user/repos")
//
// A request waits up to 30 seconds for its whole response and up to 10
// seconds to connect, and follows up to 10 redirects.
type Client struct {
	// app reports whether a package function started the client. Such a
	// client holds only changes, its options, which each request applies
	// to the client of the application that its ctx carries.
	app     bool
	changes []func(c *Client)

	logger   *slog.Logger
	basePath string
	// fake is shared by the clients made from this one, so a fake that a
	// test installs answers them all.
	fake *fake.Slot[Fake]

	transport     http.RoundTripper
	checkRedirect func(req *http.Request, via []*http.Request) error
	timeout       time.Duration
	totalTimeout  time.Duration
	beforeSending []func(req *http.Request) error
	afterResponse []func(res *Response)

	baseURL          string
	header           http.Header
	query            url.Values
	params           map[string]string
	payload          payload
	attachments      []attachment
	retry            retry
	retryWhen        func(err error, attempt int) bool
	ensureSuccessful bool

	// err is the first invalid option, which every request fails with.
	err error
}

// Options are what a client needs from the application that owns it.
// laravel.New makes the application's client with them.
type Options struct {
	// BasePath is the directory that relative file paths are relative to.
	// Empty means the working directory.
	BasePath string
	// Logger receives a debug line for each request. Nil means
	// [slog.Default].
	Logger *slog.Logger
	// UserAgent is the User-Agent header of requests that don't set their
	// own. Empty means Laravel-Go.
	UserAgent string
}

// A Fake answers an application's requests in place of the network, and
// records them, in tests. httpclienttest.New installs one with
// [Client.Fake].
type Fake interface {
	// Transport returns the transport that a request is sent with in
	// place of next. It calls next for requests it lets reach the network.
	Transport(next http.RoundTripper) http.RoundTripper
}

// ErrNotFaked is the error of a request that a fake can't answer: no
// pattern matches it while stray requests are prevented, or the sequence
// that answers it has run out. The client doesn't retry it.
var ErrNotFaked = errors.New("httpclient: no fake answers the request")

// New returns a client with the default settings, of its own rather than
// the application's, such as the one laravel.New makes for the
// application.
func New(options Options) *Client {
	return &Client{
		logger:    cmp.Or(options.Logger, slog.Default()),
		basePath:  options.BasePath,
		fake:      &fake.Slot[Fake]{},
		transport: newTransport(10 * time.Second),
		timeout:   30 * time.Second,
		header:    http.Header{"User-Agent": {cmp.Or(options.UserAgent, "Laravel-Go")}},
	}
}

// Fake makes f answer the requests of c and of every client made from it,
// in place of the network, from now on. It reports false, and changes
// nothing, when they have a fake already. httpclienttest.New calls it on the
// application's client.
func (c *Client) Fake(f Fake) bool {
	return c.fake.Set(f)
}

// newTransport returns a transport with its own connections, which waits
// up to connectTimeout to connect.
func newTransport(connectTimeout time.Duration) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext

	return transport
}

// with returns a copy of c changed by change. Slices and maps are copied
// before change sees them, so the copy never changes c.
func (c *Client) with(change func(c *Client)) *Client {
	if c.app {
		return &Client{app: true, changes: append(slices.Clip(c.changes), change)}
	}

	next := *c
	next.header = c.header.Clone()
	next.query = maps.Clone(c.query)
	next.params = maps.Clone(c.params)
	next.beforeSending = slices.Clip(c.beforeSending)
	next.afterResponse = slices.Clip(c.afterResponse)
	next.attachments = slices.Clip(c.attachments)
	change(&next)

	return &next
}

// invalid returns a copy of c whose requests fail with err, unless an
// earlier option was invalid.
func (c *Client) invalid(err error) *Client {
	return c.with(func(c *Client) {
		c.err = cmp.Or(c.err, err)
	})
}

// BaseURL returns a client whose relative URLs resolve against base: with
// https://api.example.com/v1, Get(ctx, "/users") requests
// https://api.example.com/v1/users. A query string in base, such as an API
// key, comes before the URL's own. A URL that starts with http:// or
// https:// is used as it is.
func (c *Client) BaseURL(base string) *Client {
	return c.with(func(c *Client) { c.baseURL = base })
}

// Header returns a client that sends a header, in place of any earlier
// value. A name or value that isn't valid fails each request.
func (c *Client) Header(name, value string) *Client {
	if !validHeaderName(name) {
		return c.invalid(fmt.Errorf("httpclient: %q isn't a valid header name", name))
	}
	if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
		return c.invalid(fmt.Errorf("httpclient: the %s header's value isn't valid", name))
	}

	return c.with(func(c *Client) { c.header.Set(name, value) })
}

// Headers returns a client that sends each of these headers, in place of
// any earlier values.
func (c *Client) Headers(headers map[string]string) *Client {
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		c = c.Header(name, headers[name])
	}

	return c
}

// Accept returns a client that asks for responses of this content type.
func (c *Client) Accept(contentType string) *Client {
	return c.Header("Accept", contentType)
}

// AcceptJSON returns a client that asks for JSON responses.
func (c *Client) AcceptJSON() *Client {
	return c.Accept("application/json")
}

// Token returns a client that authenticates with a bearer token.
func (c *Client) Token(token string) *Client {
	return c.Header("Authorization", "Bearer "+token)
}

// BasicAuth returns a client that authenticates with HTTP basic
// authentication.
func (c *Client) BasicAuth(username, password string) *Client {
	return c.Header("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(username+":"+password)))
}

// UserAgent returns a client that sends this User-Agent header.
func (c *Client) UserAgent(userAgent string) *Client {
	return c.Header("User-Agent", userAgent)
}

// Query returns a client that adds these query parameters to each URL,
// after any the URL has. Each call adds to the parameters.
func (c *Client) Query(values url.Values) *Client {
	return c.with(func(c *Client) {
		if c.query == nil {
			c.query = url.Values{}
		}
		for key, list := range values {
			c.query[key] = append(slices.Clip(c.query[key]), list...)
		}
	})
}

// URLParameters returns a client that fills the URL's {name} placeholders,
// with names and values in pairs:
//
//	res, err := httpclient.URLParameters("owner", owner, "repo", repo).Get(ctx, "https://api.github.com/repos/{owner}/{repo}")
//
// Each value fills one path segment, so a value such as ../admin can't
// change the path. {+name} inserts a value as it is, such as a whole base
// URL. A placeholder without a value, or a value that's empty, . or ..,
// fails the request.
func (c *Client) URLParameters(pairs ...any) *Client {
	if len(pairs)%2 != 0 {
		return c.invalid(fmt.Errorf("httpclient: give the URL parameters as names and values in pairs"))
	}

	return c.with(func(c *Client) {
		if c.params == nil {
			c.params = map[string]string{}
		}
		for i := 0; i < len(pairs); i += 2 {
			c.params[fmt.Sprint(pairs[i])] = fmt.Sprint(pairs[i+1])
		}
	})
}

// JSON returns a client that sends body as JSON. A body that can't be
// encoded fails each request.
func (c *Client) JSON(body any) *Client {
	encoded, err := json.Marshal(body)
	if err != nil {
		return c.invalid(fmt.Errorf("httpclient: the JSON body can't be encoded: %w", err))
	}

	return c.Body(encoded, "application/json")
}

// Form returns a client that sends a form, as
// application/x-www-form-urlencoded. With attachments, it sends the form's
// fields in a multipart form alongside the files.
func (c *Client) Form(values url.Values) *Client {
	return c.with(func(c *Client) { c.payload = payload{form: values} })
}

// Body returns a client that sends a raw body of this content type.
func (c *Client) Body(body []byte, contentType string) *Client {
	return c.with(func(c *Client) {
		c.payload = payload{bytes: body, contentType: contentType}
	})
}

// BodyFile returns a client that sends a file's contents as the body,
// streamed from disk rather than read into memory first. A relative path
// is relative to the application's base path.
func (c *Client) BodyFile(path, contentType string) *Client {
	return c.with(func(c *Client) {
		c.payload = payload{file: path, contentType: contentType}
	})
}

// Attach returns a client that sends a file under a form field, in a
// multipart form with any [Client.Form] fields. To send several files,
// attach each, and use the same field to send several under it.
func (c *Client) Attach(field string, file Attachment) *Client {
	return c.with(func(c *Client) {
		c.attachments = append(c.attachments, attachment{field: field, Attachment: file})
	})
}

// Timeout returns a client whose requests wait this long for the whole
// response, including its body, in place of 30 seconds. Zero means no
// limit. A streamed response's body may take longer, as long as each part
// arrives within the timeout.
func (c *Client) Timeout(timeout time.Duration) *Client {
	return c.with(func(c *Client) { c.timeout = timeout })
}

// TotalTimeout returns a client whose requests take at most this long in
// all, across every [Client.Retry] attempt and the waits between them:
//
//	httpclient.Timeout(2*time.Second).Retry(5, 200*time.Millisecond).TotalTimeout(5*time.Second)
//
// Each attempt waits for the shorter of its [Client.Timeout] and the time
// that's left, and the request stops retrying when the next wait wouldn't
// end in time. Zero, the default, means no limit.
func (c *Client) TotalTimeout(timeout time.Duration) *Client {
	return c.with(func(c *Client) { c.totalTimeout = timeout })
}

// ConnectTimeout returns a client that waits this long to connect to a
// server, in place of 10 seconds, with connections of its own. Zero means
// no limit. It replaces a [Client.Transport].
func (c *Client) ConnectTimeout(timeout time.Duration) *Client {
	transport := newTransport(timeout)

	return c.with(func(c *Client) { c.transport = transport })
}

// Transport returns a client that sends requests with transport, such as
// an [http.Transport] with a proxy, a private certificate authority, or a
// client certificate, or a transport that wraps another one, as tracing
// libraries offer. Fakes still answer its requests in tests.
func (c *Client) Transport(transport http.RoundTripper) *Client {
	return c.with(func(c *Client) { c.transport = transport })
}

// CheckRedirect returns a client that decides whether to follow redirects
// with policy, which works as [http.Client.CheckRedirect] does. To follow
// none, return [http.ErrUseLastResponse].
func (c *Client) CheckRedirect(policy func(req *http.Request, via []*http.Request) error) *Client {
	return c.with(func(c *Client) { c.checkRedirect = policy })
}

// Retry returns a client that makes up to times attempts while a request
// can't connect or gets a status outside 2xx, waiting between them. With
// one wait, it waits the same each time. With several, it waits each in
// turn, and repeats the last:
//
//	httpclient.Retry(3, 100*time.Millisecond)
//	httpclient.Retry(5, 100*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond, 800*time.Millisecond)
//
// When every attempt fails, the request returns the last attempt's error,
// as [Client.EnsureSuccessful] does. A request whose context ends, that
// isn't valid, or that no fake answers, isn't retried.
//
// A 429 or 503 response's Retry-After header, in seconds or as an HTTP
// date, sets the shortest wait before the next attempt. When it asks for
// longer than the request's [Client.Timeout], or for longer than the wait
// when there's no timeout, the request returns that response's error
// without waiting. With a [Client.TotalTimeout], the request instead stops
// retrying when the next wait wouldn't end before it. [Response.RetryAfter]
// reads the header of the response that the error holds.
//
// Requests that a fake answers don't wait between attempts, but the waits
// they skip count toward the total timeout, so they make as many attempts
// as real ones would.
func (c *Client) Retry(times int, waits ...time.Duration) *Client {
	return c.with(func(c *Client) {
		c.retry = retry{times: times, waits: waits}
		c.ensureSuccessful = true
	})
}

// RetryWhen returns a client that retries only when retry returns true,
// given the failed attempt's error and its number, from 1:
//
//	httpclient.Retry(3, 100*time.Millisecond).RetryWhen(func(err error, attempt int) bool {
//		var failed *httpclient.ConnectionError
//		return errors.As(err, &failed)
//	})
func (c *Client) RetryWhen(retry func(err error, attempt int) bool) *Client {
	return c.with(func(c *Client) { c.retryWhen = retry })
}

// EnsureSuccessful returns a client whose requests fail with a
// [*StatusError] when the status is outside 2xx, in place of returning the
// response.
func (c *Client) EnsureSuccessful() *Client {
	return c.with(func(c *Client) { c.ensureSuccessful = true })
}

// BeforeSending returns a client that runs hook on each attempt's request
// just before sending it, such as to add a header or sign the request.
// Hooks run in the order they were added. One that returns an error fails
// the request, without a retry. To limit a hook to one API, check the
// request's URL:
//
//	client.BeforeSending(func(req *http.Request) error {
//		if req.URL.Host == "api.example.com" {
//			req.Header.Set("X-Tenant", "acme")
//		}
//		return nil
//	})
//
// To read the body, use req.GetBody, so the request keeps its own.
func (c *Client) BeforeSending(hook func(req *http.Request) error) *Client {
	return c.with(func(c *Client) { c.beforeSending = append(c.beforeSending, hook) })
}

// AfterResponse returns a client that runs hook on every response,
// including each retried attempt's and faked ones, such as to record
// metrics. A streamed response's Body is nil, unless its status failed the
// request.
func (c *Client) AfterResponse(hook func(res *Response)) *Client {
	return c.with(func(c *Client) { c.afterResponse = append(c.afterResponse, hook) })
}

// Get sends a GET request.
func (c *Client) Get(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Get").Send(ctx, http.MethodGet, url)
}

// Head sends a HEAD request.
func (c *Client) Head(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Head").Send(ctx, http.MethodHead, url)
}

// Post sends a POST request. Give it a body with [Client.JSON],
// [Client.Form], or [Client.Body] first.
func (c *Client) Post(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Post").Send(ctx, http.MethodPost, url)
}

// Put sends a PUT request.
func (c *Client) Put(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Put").Send(ctx, http.MethodPut, url)
}

// Patch sends a PATCH request.
func (c *Client) Patch(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Patch").Send(ctx, http.MethodPatch, url)
}

// Delete sends a DELETE request.
func (c *Client) Delete(ctx context.Context, url string) (*Response, error) {
	return c.in(ctx, "httpclient.Delete").Send(ctx, http.MethodDelete, url)
}

// Send sends a request with any method, and reads its whole response. It
// returns the response whatever its status, unless the client was set to
// [Client.EnsureSuccessful] or [Client.Retry]. It fails with a
// [*ConnectionError] when no response arrived, after any retries.
func (c *Client) Send(ctx context.Context, method, url string) (*Response, error) {
	res, err := c.in(ctx, "httpclient.Send").send(ctx, method, url, false)
	if err != nil {
		return nil, err
	}

	return res.response, nil
}

// Stream sends a request, and returns its response as soon as the headers
// arrive, to read the body as it comes in, such as a large download or
// [Events] from an API that streams its reply. Close the body once you're
// done with it. Retries, [Client.EnsureSuccessful], and fakes work as they
// do for [Client.Send]. A failed status's error holds up to 8 KiB of the
// body.
func (c *Client) Stream(ctx context.Context, method, url string) (*http.Response, error) {
	res, err := c.in(ctx, "httpclient.Stream").send(ctx, method, url, true)
	if err != nil {
		return nil, err
	}

	return res.stream, nil
}

// in returns the client that sends c's requests: c, or the client of
// ctx's application with c's options when a package function started c.
// function names the exported function that sends, for the panic when ctx
// carries no application.
func (c *Client) in(ctx context.Context, function string) *Client {
	if !c.app {
		return c
	}

	client := scope.Get[interface{ HTTP() *Client }](ctx, function).HTTP()
	for _, change := range c.changes {
		client = client.with(change)
	}

	return client
}

// validHeaderName reports whether name is an HTTP token.
func validHeaderName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, func(r rune) bool {
		return r > 0x7e || r <= ' ' || strings.ContainsRune(`"(),/:;<=>?@[\]{}`, r)
	})
}
