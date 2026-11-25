package middleware_test

import (
	"net/url"
	"testing"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func echo(r *web.Request) *web.Response {
	return web.JSON(r.All())
}

func TestStringsAreTrimmedExceptPasswords(t *testing.T) {
	client := serve(t, settings(), func(route *routing.Router) {
		route.Post("/users", echo)
	}, middleware.TrimStrings{Except: []string{"profile.bio"}})

	client.Post("/users?page=+2+", url.Values{"name": {"  Taylor\t"}, "password": {" secret "}}).AssertJSON(map[string]any{
		"page":     "2",
		"name":     "Taylor",
		"password": " secret ",
	})

	client.PostJSON("/users", map[string]any{
		"tags":    []string{" go ", "php"},
		"age":     30,
		"profile": map[string]string{"bio": " hi ", "city": " Little Rock "},
	}).AssertJSON(map[string]any{
		"tags":    []any{"go", "php"},
		"age":     30.0,
		"profile": map[string]any{"bio": " hi ", "city": "Little Rock"},
	})
}

func TestEmptyStringsBecomeNil(t *testing.T) {
	client := serve(t, settings(), func(route *routing.Router) {
		route.Post("/users", echo)
	}, middleware.TrimStrings{}, middleware.ConvertEmptyStrings{Except: []string{"nickname"}})

	client.Post("/users", url.Values{"name": {"Taylor"}, "bio": {"   "}, "nickname": {""}}).AssertJSON(map[string]any{
		"name":     "Taylor",
		"bio":      nil,
		"nickname": "",
	})
}
