package view_test

import (
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/view"
	"go.laravel.com/web"
)

func TestAViewDoesntBorrowTheBlocksOfAViewItOnlyNames(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Views: fstest.MapFS{
			"layout.html":      {Data: []byte(`<title>{{block "title" .}}Ledger{{end}}</title>{{block "content" .}}{{end}}`)},
			"posts/index.html": {Data: []byte(`{{template "layout" .}}{{define "title"}}Posts{{end}}{{define "content"}}All posts{{end}}`)},
			"cards/post.html":  {Data: []byte(`<article>{{.}}</article>`)},
			"about.html": {Data: []byte(`{{template "layout" .}}{{define "content"}}` +
				`<a href="{{route "posts.index"}}">Posts</a>{{render "cards.post" "Hello"}}{{end}}`)},
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/posts", func(*web.Request) *web.Response { return web.View("posts.index", nil) }).Name("posts.index")
		}},
	})

	html, err := view.Render(client.Context(), "about", nil)

	want := `<title>Ledger</title><a href="http://localhost/posts">Posts</a><article>Hello</article>`
	if err != nil || string(html) != want {
		t.Errorf("about rendered %q, %v, want %q", html, err, want)
	}
}

func TestNestedLayoutsOverrideTheirParentBlocks(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Views: fstest.MapFS{
			"layout.html":       {Data: []byte(`<title>{{block "title" .}}App{{end}}</title><main>{{block "content" .}}Default{{end}}</main>`)},
			"admin/layout.html": {Data: []byte(`{{template "layout" .}}{{define "title"}}Admin{{end}}{{define "content"}}<nav>Admin</nav>{{block "admin" .}}{{end}}{{end}}`)},
			"admin/users.html":  {Data: []byte(`{{template "admin.layout" .}}{{define "admin"}}<p>Users</p>{{end}}`)},
		},
	})

	html, err := view.Render(client.Context(), "admin.users", nil)

	want := `<title>Admin</title><main><nav>Admin</nav><p>Users</p></main>`
	if err != nil || string(html) != want {
		t.Errorf("admin.users rendered %q, %v, want %q", html, err, want)
	}
}
