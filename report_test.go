package laravel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

var errIndexing = errors.New("the search index is down")

// indexJob reports a failure and carries on, as a job that calls shared
// code would.
type indexJob struct{}

func (indexJob) Handle(ctx context.Context) error {
	laravel.Report(ctx, errIndexing)
	// A guest isn't a server error, so it isn't reported.
	laravel.Report(ctx, auth.ErrUnauthenticated)

	return nil
}

type ctxKey struct{}

func TestReportReachesTheHookFromAJobARequestAndBackgroundWork(t *testing.T) {
	type report struct {
		err   error
		route string
	}
	reports := make(chan report, 8)
	hook := func(ctx context.Context, err error) {
		var route string
		if r, ok := ctx.(*web.Request); ok {
			route = r.Route().Name
		}
		reports <- report{err, route}
	}
	client := laraveltest.New(t, laravel.Options{
		Errors: web.Errors{Report: hook},
		Jobs:   []any{indexJob{}},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Post("/posts", func(r *web.Request) *web.Response {
				// Code below the handler reports with a context it derived.
				laravel.Report(context.WithValue(r, ctxKey{}, "post"), errIndexing)

				return web.NoContent()
			}).Name("posts.store")
		}},
	})

	client.Attempt(indexJob{}).AssertSucceeded()
	if got := <-reports; got.err != errIndexing || got.route != "" {
		t.Errorf("the job reported %+v, want the indexing error without a route", got)
	}
	client.AssertReported(errIndexing)

	client.PostJSON("/api/posts", nil).AssertNoContent().AssertReported(errIndexing)
	if got := <-reports; got.err != errIndexing || got.route != "posts.store" {
		t.Errorf("the request reported %+v, want the indexing error from posts.store", got)
	}

	laravel.Background(client.Context(), func(ctx context.Context) error { return errIndexing })
	select {
	case got := <-reports:
		if got.err != errIndexing {
			t.Errorf("the background work reported %v, want the indexing error", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the background work's error never reached the report hook")
	}

	select {
	case got := <-reports:
		t.Errorf("reported %v as well, want only the three server errors", got.err)
	default:
	}
}
