package middleware_test

import (
	"net/url"
	"testing"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestStringsAreTrimmedExceptPasswords(t *testing.T) {
	type queryParams struct {
		Page string `json:"page"`
	}
	type userBody struct {
		Name     string   `json:"name"`
		Password string   `json:"password"`
		Tags     []string `json:"tags"`
		Age      int      `json:"age"`
		Profile  struct {
			Bio  string `json:"bio"`
			City string `json:"city"`
		} `json:"profile"`
	}
	client := serve(t, settings(), func(route *routing.Router) {
		route.Post("/users", func(r *web.Request) *web.Response {
			q, err := r.Query[queryParams]()
			if err != nil {
				return web.Fail(err)
			}
			b, err := r.Bind[userBody]()
			if err != nil {
				return web.Fail(err)
			}

			return web.JSON(map[string]any{
				"page":     q.Page,
				"name":     b.Name,
				"password": b.Password,
				"tags":     b.Tags,
				"age":      b.Age,
				"profile":  b.Profile,
			})
		})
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
	type userBody struct {
		Name     string  `json:"name"`
		Bio      *string `json:"bio"`
		Nickname *string `json:"nickname"`
	}
	client := serve(t, settings(), func(route *routing.Router) {
		route.Post("/users", func(r *web.Request) *web.Response {
			b, err := r.Bind[userBody]()
			if err != nil {
				return web.Fail(err)
			}

			return web.JSON(b)
		})
	}, middleware.TrimStrings{}, middleware.ConvertEmptyStrings{Except: []string{"nickname"}})

	client.Post("/users", url.Values{"name": {"Taylor"}, "bio": {"   "}, "nickname": {""}}).AssertJSON(map[string]any{
		"name":     "Taylor",
		"bio":      nil,
		"nickname": "",
	})
}
