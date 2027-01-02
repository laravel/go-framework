package api

import (
	"net/http"
	"reflect"

	"go.laravel.com/web"
)

// NoContent is a zero-size response type for handlers that return 204 No
// Content with no response body. Handlers with no response body may also use
// [Action] or [ActionWith] with a plain error return.
type NoContent struct{}

// Created wraps a JSON response payload that renders with HTTP 201 Created and
// documents a 201 response in OpenAPI. Construct one with [NewCreated].
type Created[T any] struct {
	Data    T
	headers http.Header
	cookies []*http.Cookie
}

// NewCreated returns a 201 Created response carrying data:
//
//	return api.NewCreated(api.From[ProjectResource](project)), nil
func NewCreated[T any](data T) *Created[T] {
	return &Created[T]{Data: data}
}

// WithHeader sets header key to value on the 201 response and returns c.
func (c *Created[T]) WithHeader(key, value string) *Created[T] {
	if c.headers == nil {
		c.headers = http.Header{}
	}
	c.headers.Set(key, value)
	return c
}

// WithCookie attaches cookie to the 201 response and returns c.
func (c *Created[T]) WithCookie(cookie *http.Cookie) *Created[T] {
	c.cookies = append(c.cookies, cookie)
	return c
}

func (c Created[T]) toWebResponse() *web.Response {
	return applyEnvelope(web.Created(c.Data), c.headers, c.cookies)
}

func (Created[T]) apiResponseSpec() (int, reflect.Type) {
	return http.StatusCreated, reflect.TypeFor[T]()
}

// Accepted wraps a JSON response payload that renders with HTTP 202 Accepted
// and documents a 202 response in OpenAPI. Construct one with [NewAccepted].
type Accepted[T any] struct {
	Data    T
	headers http.Header
	cookies []*http.Cookie
}

// NewAccepted returns a 202 Accepted response carrying data.
func NewAccepted[T any](data T) *Accepted[T] {
	return &Accepted[T]{Data: data}
}

// WithHeader sets header key to value on the 202 response and returns a.
func (a *Accepted[T]) WithHeader(key, value string) *Accepted[T] {
	if a.headers == nil {
		a.headers = http.Header{}
	}
	a.headers.Set(key, value)
	return a
}

// WithCookie attaches cookie to the 202 response and returns a.
func (a *Accepted[T]) WithCookie(cookie *http.Cookie) *Accepted[T] {
	a.cookies = append(a.cookies, cookie)
	return a
}

func (a Accepted[T]) toWebResponse() *web.Response {
	return applyEnvelope(web.JSON(a.Data).WithStatus(http.StatusAccepted), a.headers, a.cookies)
}

func (Accepted[T]) apiResponseSpec() (int, reflect.Type) {
	return http.StatusAccepted, reflect.TypeFor[T]()
}

// Response wraps a 200 OK JSON payload of type T with custom headers or
// cookies while preserving T in the OpenAPI specification. Construct one with
// [JSON]. For HTTP status codes other than 200, 201 ([Created]), 202
// ([Accepted]), or 204 ([NoContent]), use [Raw] (or return [*web.Response])
// and document the status with [Endpoint.Response].
type Response[T any] struct {
	Data    T
	headers http.Header
	cookies []*http.Cookie
}

// JSON returns a 200 OK JSON [*Response] carrying data that supports chaining
// custom headers or cookies:
//
//	return api.JSON(res).WithHeader("X-Request-Id", id), nil
func JSON[T any](data T) *Response[T] {
	return &Response[T]{Data: data}
}

// WithHeader sets header key to value on res and returns res.
func (res *Response[T]) WithHeader(key, value string) *Response[T] {
	if res.headers == nil {
		res.headers = http.Header{}
	}
	res.headers.Set(key, value)
	return res
}

// WithCookie attaches cookie to res and returns res.
func (res *Response[T]) WithCookie(cookie *http.Cookie) *Response[T] {
	res.cookies = append(res.cookies, cookie)
	return res
}

func (res Response[T]) toWebResponse() *web.Response {
	return applyEnvelope(web.JSON(res.Data), res.headers, res.cookies)
}

func (Response[T]) apiResponseSpec() (int, reflect.Type) {
	return http.StatusOK, reflect.TypeFor[T]()
}

type webResponder interface {
	toWebResponse() *web.Response
}

type responseSpecProvider interface {
	apiResponseSpec() (status int, bodyType reflect.Type)
}

var (
	noContentType    = reflect.TypeFor[NoContent]()
	noContentPtrType = reflect.TypeFor[*NoContent]()
	webResponseType  = reflect.TypeFor[*web.Response]()
	responseSpecType = reflect.TypeFor[responseSpecProvider]()
)

func encodeOutput(out any, err error) *web.Response {
	if err != nil {
		return web.Fail(err)
	}
	if out == nil {
		return web.NoContent()
	}
	switch v := out.(type) {
	case *web.Response:
		if v == nil {
			return web.NoContent()
		}
		return v
	case NoContent, *NoContent:
		return web.NoContent()
	case webResponder:
		if rv := reflect.ValueOf(out); rv.Kind() == reflect.Pointer && rv.IsNil() {
			status, _ := inferOutputSpec(rv.Type())
			return web.NoContent().WithStatus(status)
		}
		return v.toWebResponse()
	}
	return web.JSON(out)
}

func inferOutputSpec(outType reflect.Type) (status int, bodyType reflect.Type) {
	if outType == nil || outType == noContentType || outType == noContentPtrType {
		return http.StatusNoContent, nil
	}
	if outType == webResponseType {
		return http.StatusOK, nil
	}
	if outType.Implements(responseSpecType) {
		var val reflect.Value
		if outType.Kind() == reflect.Pointer {
			val = reflect.New(outType.Elem())
		} else {
			val = reflect.New(outType).Elem()
		}
		return val.Interface().(responseSpecProvider).apiResponseSpec()
	}
	if reflect.PointerTo(outType).Implements(responseSpecType) {
		return reflect.New(outType).Interface().(responseSpecProvider).apiResponseSpec()
	}

	return http.StatusOK, outType
}

func applyEnvelope(res *web.Response, headers http.Header, cookies []*http.Cookie) *web.Response {
	for k, vals := range headers {
		for _, v := range vals {
			res.Header.Add(k, v)
		}
	}
	for _, c := range cookies {
		res.WithCookie(c)
	}
	return res
}
