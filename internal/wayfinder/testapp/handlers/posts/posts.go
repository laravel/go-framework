// Package posts holds the handlers the wayfinder tests generate actions for.
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/web"

	"go.laravel.com/internal/wayfinder/testapp/models"
)

// Index lists posts.
func Index(*web.Request) *web.Response { return web.Text("index") }

// Show shows a post.
func Show(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(post.Title)
}

// ByPermalink shows a post found by its permalink.
func ByPermalink(r *web.Request) *web.Response {
	if _, err := model.FromRouteBy[models.Post](r, "post", "permalink"); err != nil {
		return web.Fail(err)
	}

	return web.Text("ok")
}

// Team shows a team found by its route key.
func Team(r *web.Request) *web.Response {
	if _, err := model.FromRoute[models.Team](r, "team"); err != nil {
		return web.Fail(err)
	}

	return web.Text("ok")
}

// Delete deletes a post. Its name is reserved in JavaScript.
func Delete(*web.Request) *web.Response { return web.Text("deleted") }

// Archive answers two routes.
func Archive(*web.Request) *web.Response { return web.Text("archive") }

// Admin groups handlers that hang off a receiver.
type Admin struct{}

// HTMLReport shows a report. Its name starts with an acronym.
func (*Admin) HTMLReport(*web.Request) *web.Response { return web.Text("report") }

// Comment shows a comment found through a query builder.
func Comment(r *web.Request) *web.Response {
	if _, err := model.Query[models.Comment]().FromRoute(r, "comment"); err != nil {
		return web.Fail(err)
	}

	return web.Text("ok")
}

// Tag shows a tag found by its route key.
func Tag(r *web.Request) *web.Response {
	if _, err := model.FromRoute[models.Tag](r, "tag"); err != nil {
		return web.Fail(err)
	}

	return web.Text("ok")
}

// Pages groups handlers on a value receiver.
type Pages struct{}

// Index lists pages.
func (Pages) Index(*web.Request) *web.Response { return web.Text("pages") }

// Resource groups handlers on a generic receiver.
type Resource[T any] struct{}

// Show shows a resource.
func (*Resource[T]) Show(*web.Request) *web.Response { return web.Text("resource") }
