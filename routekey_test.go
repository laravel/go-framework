package laravel_test

import (
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

type linkedPost struct {
	ID    int64
	Slug  string
	Title string
}

type linkedPage struct {
	ID        int64
	Permalink string
}

func (linkedPage) RouteKeyName() string { return "permalink" }

func TestURLsToRoutesTakeModels(t *testing.T) {
	hello := linkedPost{ID: 42, Slug: "hello-world", Title: "Hello"}
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/posts/{post}", text("post")).Name("posts.show")
		route.Get("/blog/{post:slug}", text("blog")).Name("blog.show")
		route.Get("/pages/{page}", text("page")).Name("pages.show")
		route.Get("/tags/{tag:name}", text("tag")).Name("tags.show")
		route.Get("/links", func(r *web.Request) *web.Response {
			var links []string
			for _, params := range [][]any{
				{"posts.show", "post", &hello},
				{"blog.show", "post", hello},
				{"pages.show", "page", &linkedPage{ID: 7, Permalink: "about-us"}},
				{"posts.show", "post", 1, "related", &hello},
			} {
				link, err := urls.Route(r, params[0].(string), params[1:]...)
				if err != nil {
					return web.Fail(err)
				}
				links = append(links, link)
			}

			return web.Text(strings.Join(links, " "))
		})
		route.Get("/latest", func(*web.Request) *web.Response {
			return web.RedirectRoute("blog.show", &hello)
		})
		route.Get("/broken", func(r *web.Request) *web.Response {
			_, err := urls.Route(r, "tags.show", "tag", &hello)

			return web.Text(err.Error())
		})
	}}})

	client.GetRoute("blog.show", &hello).AssertOK().AssertSee("blog")
	client.Get("/links").AssertOK().AssertSee("http://example.com/posts/42 http://example.com/blog/hello-world http://example.com/pages/about-us http://example.com/posts/1?related=42")
	client.WithoutRedirects().Get("/latest").AssertHeader("Location", "http://example.com/blog/hello-world")
	client.Get("/broken").AssertSee(`urls: route "tags.show": the "tag" parameter: model: laravel_test.linkedPost has no name column`)
}

func TestRouteMatchesModelsByName(t *testing.T) {
	page := linkedPage{ID: 7, Permalink: "news"}
	post := linkedPost{ID: 42, Slug: "hello-world"}
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/pages/{linked_page}/posts/{linked_post:slug}", text("post")).Name("posts.show")
		route.Domain("{linked_page}.example.com").Get("/posts/{linked_post}", text("post")).Name("tenant.show")
		route.Get("/compare/{before}/{after}", text("diff")).Name("compare")
		route.Get("/latest", func(*web.Request) *web.Response {
			return web.RedirectRoute("posts.show", &post, &page)
		})
	}}}, laraveltest.Env(map[string]string{"APP_URL": "http://example.com"}))

	const link = "http://example.com/pages/news/posts/hello-world"
	for _, args := range [][]any{
		{&post, page},
		{"linked_page", &page, "linked_post", &post},
		{urls.Params{"linked_post": &post, "linked_page": &page}},
	} {
		if got := client.Route("posts.show", args...); got != link {
			t.Errorf("posts.show with %v = %q, want %q", args, got, link)
		}
	}
	client.GetRoute("posts.show", &page, &post).AssertOK().AssertSee("post")
	client.WithoutRedirects().Get("/latest").AssertHeader("Location", link)

	if got := client.Route("tenant.show", post, &page); got != "http://news.example.com/posts/42" {
		t.Errorf("tenant.show = %q", got)
	}
	want := client.SignedRoute("posts.show", "linked_page", "news", "linked_post", "hello-world")
	if got := client.SignedRoute("posts.show", &post, &page); got != want {
		t.Errorf("signed URL = %q, want %q", got, want)
	}

	other := linkedPost{ID: 99}
	if got := client.Route("compare", "before", &post, "after", &other); got != "http://example.com/compare/42/99" {
		t.Errorf("compare = %q", got)
	}
	for _, tc := range []struct {
		route string
		args  []any
	}{
		{"compare", []any{&post, &other}},
		{"posts.show", []any{&page, &post, &other}},
		{"posts.show", []any{&page, 42}},
		{"posts.show", []any{&page, (*linkedPost)(nil)}},
	} {
		if _, err := urls.Route(client.Context(), tc.route, tc.args...); err == nil || !strings.Contains(err.Error(), "explicitly") {
			t.Errorf("%s with %v: got %v, want an error asking for explicit names", tc.route, tc.args, err)
		}
	}
}
