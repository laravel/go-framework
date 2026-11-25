package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func methods(route *routing.Router) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		route.Match([]string{method}, "/photos", func(r *web.Request) *web.Response {
			return web.Text(r.Method + " " + r.String("title"))
		})
	}
}

func TestFormsReachOtherMethods(t *testing.T) {
	client := serve(t, settings(), methods, middleware.SpoofMethods{})

	client.Post("/photos", url.Values{"title": {"Sunset"}}).AssertSee("POST Sunset")
	client.Post("/photos", url.Values{"_method": {"put"}, "title": {"Sunset"}}).AssertSee("PUT Sunset")
	client.Post("/photos", url.Values{"_method": {"PATCH"}}).AssertSee("PATCH")
	client.Post("/photos", url.Values{"_method": {"GET"}}).AssertSee("POST")
	client.Post("/photos", url.Values{"_method": {"TRACE"}}).AssertSee("POST")
	client.Post("/photos?_method=DELETE", nil).AssertSee("DELETE")
	client.Post("/photos?_method=DELETE", url.Values{"_method": {"PUT"}}).AssertSee("PUT")

	client.Upload("/photos", url.Values{"_method": {"DELETE"}, "title": {"Sunset"}}, webtest.File{
		Field: "photo", Name: "sunset.jpg", Content: []byte("jpeg"),
	}).AssertSee("DELETE Sunset")
}

func TestTheOverrideHeaderDecidesAlone(t *testing.T) {
	client := serve(t, settings(), methods, middleware.SpoofMethods{})

	client.WithHeader("X-HTTP-Method-Override", "DELETE").Post("/photos", nil).AssertSee("DELETE")
	client.WithHeader("X-HTTP-Method-Override", "GET").Post("/photos", url.Values{"_method": {"PUT"}}).AssertSee("POST")
}

func TestOnlyPostedFormsAreSpoofed(t *testing.T) {
	client := serve(t, settings(), methods, middleware.SpoofMethods{})

	client.Get("/photos?_method=DELETE").AssertSee("GET")
	client.PostJSON("/photos", map[string]string{"_method": "DELETE"}).AssertSee("POST")
}

func TestAMethodFieldBeyondTheStartOfTheBodyIsNotSeen(t *testing.T) {
	client := serve(t, settings(), methods, middleware.SpoofMethods{})
	title := strings.Repeat("a", 64<<10)

	form := httptest.NewRequest(http.MethodPost, "/photos", strings.NewReader("title="+title+"&_method=PUT"))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	res := client.Do(form)
	if res.Body != "POST "+title {
		t.Errorf("the request was answered with %.20q of %d bytes, want POST and the whole title", res.Body, len(res.Body))
	}
}

func TestTheBodyIsStillReadUnderTheRoutesLimits(t *testing.T) {
	client := serve(t, settings(), func(route *routing.Router) {
		route.Put("/photos", text("stored")).Limits(web.Limits{Body: 16})
	}, middleware.SpoofMethods{})

	client.Post("/photos", url.Values{"_method": {"PUT"}}).AssertOK()
	client.Post("/photos", url.Values{"_method": {"PUT"}, "title": {"A long title"}}).AssertStatus(http.StatusRequestEntityTooLarge)
}
