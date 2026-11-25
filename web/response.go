package web

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/cookie"
	"github.com/laravel/go-framework/urls"
)

// A Response is what a handler returns. It is a plain value until the kernel
// writes it, so middleware can change its status, headers, and cookies after
// the handler has run.
type Response struct {
	// Status is the status code. Zero means 200.
	Status int
	// Header holds the response's headers.
	Header http.Header
	// Body is the response's content. It is nil for a file, a download, and
	// a stream, which are written straight to the connection.
	Body []byte

	stream  func(w http.ResponseWriter, r *Request)
	cookies []*http.Cookie
	pending []func(r *Request, res *Response) error
	err     error
	// callers are the frames that called Fail with a server error, for its
	// report.
	callers []uintptr
	view    *viewRender
	cause   error
}

func newResponse(contentType string, body []byte) *Response {
	res := &Response{Status: http.StatusOK, Header: http.Header{}, Body: body}
	if contentType != "" {
		res.Header.Set("Content-Type", contentType)
	}

	return res
}

// Text returns a plain text response.
func Text(text string) *Response {
	return newResponse("text/plain; charset=utf-8", []byte(text))
}

// HTML returns an HTML response.
func HTML(html string) *Response {
	return newResponse("text/html; charset=utf-8", []byte(html))
}

// JSON returns value encoded as JSON. A value that can't be encoded makes
// the response a 500.
func JSON(value any) *Response {
	body, err := json.Marshal(value)
	res := newResponse("application/json", body)
	if err != nil {
		res.err = fmt.Errorf("web: encoding a JSON response: %w", err)
	}

	return res
}

// Created returns value encoded as JSON with a 201 status, for a handler
// that stored something new.
func Created(value any) *Response {
	return JSON(value).WithStatus(http.StatusCreated)
}

// NoContent returns an empty response with a 204 status.
func NoContent() *Response {
	res := newResponse("", nil)
	res.Status = http.StatusNoContent

	return res
}

// Redirect returns a 302 redirect to a path or URL.
func Redirect(location string) *Response {
	res := newResponse("", nil)
	res.Status = http.StatusFound
	res.Header.Set("Location", location)

	return res
}

// RedirectRoute returns a redirect to the route with the given name, with
// its parameters as names and values in pairs, as [urls.Route]
// takes them:
//
//	return web.RedirectRoute("posts.show", "post", &post)
//
// A name or parameters that match no route make the response a 500.
func RedirectRoute(name string, params ...any) *Response {
	return Redirect("").Then(func(r *Request, res *Response) error {
		location, err := urls.Route(r, name, params...)
		res.Header.Set("Location", location)

		return err
	})
}

// Back returns a redirect to the page the visitor came from: the request's
// Referer, or else the last page the session saw, or else the home page.
func Back() *Response {
	return Redirect("").Then(func(r *Request, res *Response) error {
		res.Header.Set("Location", r.previousURL())

		return nil
	})
}

func (r *Request) previousURL() string {
	if referer := r.Header.Get("Referer"); referer != "" {
		return referer
	}
	if r.HasSession() {
		if previous := r.Session().PreviousURL(); previous != "" {
			return previous
		}
	}

	return r.Root() + "/"
}

// Then registers a function that finishes the response once it meets its
// request, before middleware that runs around the route sees it. A response
// type of your own uses it to read the request's session or headers:
//
//	func Page(component string) *web.Response {
//		return web.HTML("").Then(func(r *web.Request, res *web.Response) error {
//			// ...
//		})
//	}
//
// An error makes the response that error's response.
func (res *Response) Then(finish func(r *Request, res *Response) error) *Response {
	res.pending = append(res.pending, finish)

	return res
}

// Cause returns the error that Laravel rendered its own error page or JSON
// for, or nil for any other response, including one that an error's
// [Responder] or [Errors.Render] built. On a [Fail] response that hasn't
// been rendered yet, such as one a test gets from calling a handler, it
// returns the error the response stands for.
func (res *Response) Cause() error {
	if res.cause != nil {
		return res.cause
	}

	return res.err
}

// WithStatus sets the status code.
func (res *Response) WithStatus(status int) *Response {
	res.Status = status

	return res
}

// WithHeader sets a header, replacing any value it had.
func (res *Response) WithHeader(key, value string) *Response {
	res.Header.Set(key, value)

	return res
}

// WithCookie adds a cookie to the response, in place of any it has with the
// same name, path, and domain. The cookie package builds cookies:
//
//	return web.Text("Saved").WithCookie(cookie.Forever("theme", "dark"))
//
// When the response is sent, a cookie without a Path, Domain, or SameSite
// takes the session cookie's, and it is Secure when the session cookie is.
// Browsers ignore a cookie over 4096 bytes, so a larger one fails the
// request in debug mode and in tests, and is reported otherwise.
func (res *Response) WithCookie(cookie *http.Cookie) *Response {
	res.cookies = slices.DeleteFunc(res.cookies, func(existing *http.Cookie) bool {
		return existing.Name == cookie.Name && existing.Path == cookie.Path && existing.Domain == cookie.Domain
	})
	res.cookies = append(res.cookies, cookie)

	return res
}

// WithoutCookie removes a cookie from the browser by sending it expired,
// with the session cookie's path and domain. For a cookie set with its own
// path or domain, pass [cookie.Forget] to WithCookie with them set.
func (res *Response) WithoutCookie(name string) *Response {
	return res.WithCookie(cookie.Forget(name))
}

// Cookies returns the cookies the response sets. Middleware may replace
// the elements of the slice.
func (res *Response) Cookies() []*http.Cookie {
	return res.cookies
}

// With flashes a value to the session, so the next request can read it and
// the one after can't. Use it with a redirect:
//
//	return web.Back().With("status", "Profile saved.")
//
// It needs the route to have a session.
func (res *Response) With(key string, value any) *Response {
	return res.Then(func(r *Request, _ *Response) error {
		if !r.HasSession() {
			r.state.kernel.logger().WarnContext(r.Context(), "data flashed with a response was dropped, since the route has no session; flash data needs the StartSession middleware", "key", key)
			return nil
		}
		r.Session().Flash(key, value)

		return nil
	})
}

// WithInput flashes input to the session, so a form can show what the
// visitor typed once it's shown again. Password fields and the fields in
// [Errors.DontFlash] are never kept.
func (res *Response) WithInput(input map[string]any) *Response {
	return res.Then(func(r *Request, _ *Response) error {
		if r.HasSession() {
			r.flashInput(input)
		}

		return nil
	})
}

// WithFragment sets the fragment of a redirect's URL, the part after #.
func (res *Response) WithFragment(fragment string) *Response {
	return res.Then(func(_ *Request, res *Response) error {
		location, _, _ := strings.Cut(res.Header.Get("Location"), "#")
		res.Header.Set("Location", location+"#"+strings.TrimPrefix(fragment, "#"))

		return nil
	})
}

// finish settles what the response couldn't know until it met its request,
// such as a redirect's URL and the session's flash data. It is safe to call
// again.
func (res *Response) finish(r *Request) error {
	if res.Header == nil {
		res.Header = http.Header{}
	}
	if res.err != nil {
		return res.err
	}

	pending := res.pending
	res.pending = nil
	for _, settle := range pending {
		if err := settle(r, res); err != nil {
			return err
		}
	}

	if location := res.Header.Get("Location"); strings.ContainsAny(location, "\r\n\x00") {
		return fmt.Errorf("web: can't redirect to %q: it isn't a valid header value", location)
	}

	return nil
}

// write sends the response to the client.
func (res *Response) write(w http.ResponseWriter, r *Request) {
	header := w.Header()
	for key, values := range res.Header {
		header[key] = values
	}
	for _, cookie := range res.cookies {
		http.SetCookie(w, r.finishCookie(cookie))
	}

	if res.stream != nil {
		res.stream(w, r)
		return
	}

	status := res.status()
	if bodyAllowed(status) {
		header.Set("Content-Length", strconv.Itoa(len(res.Body)))
	}
	w.WriteHeader(status)
	if bodyAllowed(status) && r.Method != http.MethodHead {
		w.Write(res.Body)
	}
}

func (res *Response) status() int {
	return cmp.Or(res.Status, http.StatusOK)
}

func bodyAllowed(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

// File returns the file at path, shown in the browser. Its content type
// comes from its extension unless you set the Content-Type header. The
// response answers range and conditional requests, so browsers can cache the
// file and resume it.
//
// A relative path resolves against the application's base path. A file that
// doesn't exist is a 404.
func File(path string) *Response {
	return fileResponse(path, "inline", "")
}

// Download returns the file at path as a download. The browser saves it
// under name, or under the file's own name when name is "".
//
// To delete a temporary file once it has been sent, register the removal
// with the request:
//
//	r.OnFinish(func() { os.Remove(path) })
func Download(path, name string) *Response {
	if name == "" {
		name = filepath.Base(path)
	}

	return fileResponse(path, "attachment", name)
}

func fileResponse(path, kind, name string) *Response {
	res := newResponse("", nil)
	if name != "" {
		res.Header.Set("Content-Disposition", contentDisposition(kind, name))
	}

	return res.Then(func(r *Request, res *Response) error {
		if !filepath.IsAbs(path) {
			path = filepath.Join(config.From(r).App.BasePath, path)
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return &Error{Status: http.StatusNotFound, Err: err}
		}

		res.stream = func(w http.ResponseWriter, r *Request) { serveFile(w, r, path) }

		return nil
	})
}

func serveFile(w http.ResponseWriter, r *Request, path string) {
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, statusText(http.StatusNotFound), http.StatusNotFound)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		http.Error(w, statusText(http.StatusNotFound), http.StatusNotFound)
		return
	}

	serveContent(w, r, filepath.Base(path), info.ModTime(), file)
}

// serveContent sends content, answering range and conditional requests.
func serveContent(w http.ResponseWriter, r *Request, name string, modified time.Time, content io.ReadSeeker) {
	request := r.Request
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Range and conditional headers describe a GET. On a POST that
		// answers with a file, they would turn the file into a 412.
		request = r.Request.Clone(r.Context())
		for _, name := range []string{"Range", "If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
			request.Header.Del(name)
		}
	}

	http.ServeContent(w, request, name, modified, content)
}

// Attachment returns content the application makes as a download named
// name, such as a PDF that another service returns. The content is sent as
// it is read, so it needn't fit in memory, and it is closed afterward when
// it is an [io.Closer]. The content type comes from the name's extension
// unless you set the Content-Type header.
//
// For a file on disk, use [Download], which also answers range requests.
func Attachment(name string, content io.Reader) *Response {
	return StreamDownload(name, func(w io.Writer) error {
		if closer, ok := content.(io.Closer); ok {
			defer closer.Close()
		}
		_, err := io.Copy(w, content)

		return err
	})
}

// StreamDownload returns a download named name whose content produce
// writes as it's sent, such as a CSV export of every row of a table:
//
//	return web.StreamDownload("users.csv", func(w io.Writer) error {
//		rows := csv.NewWriter(w)
//		// Write each user...
//		rows.Flush()
//
//		return rows.Error()
//	})
//
// It is a [Stream] that the browser saves, so produce runs as Stream's does.
// The content type comes from the name's extension unless you set the
// Content-Type header.
func StreamDownload(name string, produce func(w io.Writer) error) *Response {
	contentType := mime.TypeByExtension(filepath.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	return Stream(produce).
		WithHeader("Content-Type", contentType).
		WithHeader("Content-Disposition", contentDisposition("attachment", name))
}

// contentDisposition returns a Content-Disposition value with an ASCII
// filename for every browser and, when the name has more than ASCII, the
// exact name in filename*, as RFC 6266 defines.
func contentDisposition(kind, name string) string {
	var fallback strings.Builder
	for _, char := range name {
		switch {
		case char < ' ' || char == 0x7f || char == '"' || char == '\\' || char == '/':
			fallback.WriteByte('_')
		case char == '%':
		case char > 0x7f:
			fallback.WriteByte('_')
		default:
			fallback.WriteRune(char)
		}
	}

	value := fmt.Sprintf(`%s; filename="%s"`, kind, fallback.String())
	if fallback.String() == name {
		return value
	}

	var exact strings.Builder
	for _, b := range []byte(name) {
		if b < 0x80 && (isAlphanumeric(b) || strings.IndexByte("!#$&+-.^_`|~", b) >= 0) {
			exact.WriteByte(b)
		} else {
			fmt.Fprintf(&exact, "%%%02X", b)
		}
	}

	return value + "; filename*=UTF-8''" + exact.String()
}

func isAlphanumeric(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
