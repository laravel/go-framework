package handlers

import (
	"context"

	"example.com/app/models"
	"go.laravel.com/inertia"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

// StorePost is a new post.
type StorePost struct {
	Title  string                       `json:"title"`
	Body   *string                      `json:"body"`
	Status validation.Sometimes[string] `json:"status"`
}

func (f *StorePost) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Title, rule.Required))
}

func Store(r *web.Request) *web.Response {
	_, _ = r.Validate[StorePost]()
	return nil
}

func Show(r *web.Request) *web.Response {
	post, _ := model.FromRoute[models.Post](r, "post")
	return inertia.Render("posts/show", inertia.Props{
		"post":      post,
		"auth.user": "x",
		"count":     1,
		"debug":     models.Debug{},
		"related": inertia.Defer(func(ctx context.Context) ([]models.Post, error) {
			return nil, nil
		}),
	})
}

// Dashboard is a typed page.
type Dashboard struct {
	Total int `json:"total"`
}

func (Dashboard) Component() string { return "Dashboard" }

func Home(r *web.Request) *web.Response {
	return inertia.RenderPage(Dashboard{})
}

//wayfinder:ignore
func Hook(r *web.Request) *web.Response { return nil }

func Share(r *web.Request) (inertia.Props, error) {
	return inertia.Props{"appName": "app", "user": models.CurrentUser()}, nil
}

var Middleware = inertia.Middleware{Share: Share, AllErrors: true}
