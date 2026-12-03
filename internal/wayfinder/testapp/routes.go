// Package testapp is the application the wayfinder tests generate for.
package testapp

import (
	"net/http"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"go.laravel.com/internal/wayfinder/testapp/handlers/posts"
	"go.laravel.com/internal/wayfinder/testapp/models"
)

// Web registers the application's routes.
func Web(route *routing.Router, _ *config.Config) {
	admin := &posts.Admin{}

	route.Get("/posts", posts.Index).Name("posts.index")
	route.Get("/posts/{post}", posts.Show).Name("posts.show")
	route.Delete("/posts/{post}", posts.Delete).Name("posts.destroy")
	route.Get("/p/{post:permalink}", posts.ByPermalink)
	route.Get("/teams/{team}", posts.Team).Name("teams.show")
	route.Get("/archive", posts.Archive)
	route.Get("/archive/all", posts.Archive)
	route.Get("/admin/report", admin.HTMLReport).Name("admin.report")
	route.Domain("{team}.example.com").Get("/home", posts.Index).Name("team.home")
	route.Get("/about", func(*web.Request) *web.Response {
		return web.Text("about")
	}).Name("about")
	route.Get("/comments/{comment}", posts.Comment)
	route.Get("/tags/{tag}", posts.Tag)
	route.Get("/scores/{tag:score}", posts.Tag)
	route.Get("/pages", posts.Pages{}.Index).Name("pages.index")
	route.Get("/resources", (&posts.Resource[models.Post]{}).Show)
	route.Handle("/hook", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).Name("hook")
	route.Fallback(func(*web.Request) *web.Response { return web.Text("404") })
}
