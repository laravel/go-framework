package laravel_test

import (
	"context"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	laravel "go.laravel.com"
)

var sink *config.Config

func BenchmarkConfigFromARequest(b *testing.B) {
	var ctx context.Context
	options := laravel.Options{Config: laraveltest.Config(), Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
		route.Get("/ctx", func(r *web.Request) *web.Response {
			ctx = r.Context()

			return web.NoContent()
		})
	}}}
	laraveltest.New(b, options).Get("/api/ctx").AssertNoContent()

	for b.Loop() {
		sink = config.From(ctx)
	}
}

type benchPost struct {
	ID    int64
	Title string
}

func (benchPost) TableName() string { return "bench_posts" }

func BenchmarkModelFind(b *testing.B) {
	var ctx context.Context
	options := laravel.Options{Config: laraveltest.Config(), Drivers: []db.Driver{sqlite.Driver}, Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
		route.Get("/ctx", func(r *web.Request) *web.Response {
			// The request's context ends with the request, so the loop
			// keeps its values without its cancellation.
			ctx = context.WithoutCancel(r.Context())

			return web.NoContent()
		})
	}}}
	options.Config.Database.URL = "sqlite::memory:"
	client := laraveltest.New(b, options)
	client.Get("/api/ctx").AssertNoContent()
	for _, statement := range []string{"create table bench_posts (id integer primary key, title text)", "insert into bench_posts (title) values ('Hello')"} {
		if _, err := db.Exec(client.Context(), statement); err != nil {
			b.Fatal(err)
		}
	}

	for b.Loop() {
		if _, err := model.Find[benchPost](ctx, 1); err != nil {
			b.Fatal(err)
		}
	}
}
