package routing_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func TestTheClosestLimitWins(t *testing.T) {
	client := serve(t, func(route *routing.Router) {
		small := route.Limits(web.Limits{Body: 16})
		small.Post("/small", say("small"))
		small.Post("/large", say("large")).Limits(web.Limits{Body: 64})
		small.Post("/any", say("any")).Limits(web.Limits{Body: web.NoLimit})
		route.Post("/default", say("default"))
	})
	form := url.Values{"note": {strings.Repeat("a", 32)}}

	client.Post("/small", form).AssertStatus(http.StatusRequestEntityTooLarge)
	client.Post("/large", form).AssertOK()
	client.Post("/any", url.Values{"note": {strings.Repeat("a", 4<<20)}}).AssertOK()
	client.Post("/default", form).AssertOK()
	client.Post("/default", url.Values{"note": {strings.Repeat("a", 2<<20)}}).AssertStatus(http.StatusRequestEntityTooLarge)
}

func TestMiddlewareReadsInputUnderTheRoutesLimits(t *testing.T) {
	var seen string
	reads := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		var body struct {
			Note string `json:"note"`
		}
		if err := r.BindInto(&body); err == nil {
			seen = body.Note
		}

		return next(r)
	})
	client := serve(t, func(route *routing.Router) {
		route.Middleware(reads).Limits(web.Limits{Body: 16}).Post("/notes", say("stored")).Limits(web.Limits{Body: 64})
	})

	note := strings.Repeat("a", 32)
	client.Post("/notes", url.Values{"note": {note}}).AssertOK()
	if seen != note {
		t.Errorf("the middleware read %q, want %q", seen, note)
	}
}

func TestARouteThatTakesTooLongIsA503(t *testing.T) {
	wait := func(r *web.Request) *web.Response {
		select {
		case <-r.Context().Done():
			return web.Text("too late")
		case <-time.After(50 * time.Millisecond):
			return web.Text("done")
		}
	}
	router := routing.New()
	quick := router.Timeout(time.Millisecond)
	quick.Get("/quick", wait)
	quick.Get("/patient", wait).Timeout(time.Minute)
	quick.Get("/unbounded", wait).Timeout(0)
	router.Get("/default", wait)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}
	var reported []string
	k := kernel(handler, router)
	k.Errors.Report = func(_ context.Context, err error) { reported = append(reported, err.Error()) }
	client := webtest.New(t, k)

	client.Get("/quick").AssertStatus(http.StatusServiceUnavailable).AssertSee("Service Unavailable")
	client.Get("/patient").AssertOK().AssertSee("done")
	client.Get("/unbounded").AssertOK()
	client.Get("/default").AssertOK()
	if diff := cmp.Diff([]string{"Service Unavailable: routing: GET /quick took longer than 1ms to answer"}, reported); diff != "" {
		t.Errorf("reported errors (-want +got):\n%s", diff)
	}
}

func TestATimeoutCoversTheRoutesMiddleware(t *testing.T) {
	stopped := make(chan error, 1)
	slow := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		<-r.Context().Done()
		stopped <- r.Context().Err()

		return next(r)
	})
	client := serve(t, func(route *routing.Router) {
		route.Middleware(slow).Timeout(time.Millisecond).Get("/", say("home"))
	})

	client.Get("/").AssertStatus(http.StatusServiceUnavailable)
	if err := <-stopped; err == nil {
		t.Error("the request's context wasn't canceled at the deadline")
	}
}
