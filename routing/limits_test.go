package routing_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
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

func TestJSONKeyBudgetScalesWithBodyLimit(t *testing.T) {
	readJSON := func(r *web.Request) *web.Response {
		if _, err := r.JSON[map[string]any](); err != nil {
			return web.Fail(err)
		}

		return web.Text("ok")
	}
	client := serve(t, func(route *routing.Router) {
		route.Post("/default", say("ok"))
		route.Post("/default-json", readJSON)
		route.Post("/large", say("ok")).Limits(web.Limits{Body: 10 << 20})
		route.Post("/unlimited", say("ok")).Limits(web.Limits{Body: web.NoLimit})
		route.Post("/tight", say("ok")).Limits(web.Limits{Body: 64 << 10})
	})

	underLongKey := func(keyLen, items int) map[string]any {
		values := make([]int, items)
		return map[string]any{strings.Repeat("k", keyLen): values}
	}

	// Default Body limit (2 MiB) caps cumulative JSON key bytes at 20 MiB.
	client.PostJSON("/default", underLongKey(64<<10, 320)).AssertStatus(http.StatusRequestEntityTooLarge)
	client.PostJSON("/default-json", underLongKey(64<<10, 320)).AssertStatus(http.StatusRequestEntityTooLarge)
	client.PostJSON("/default", underLongKey(64<<10, 300)).AssertOK()

	// Raising or removing Limits.Body scales or removes the JSON key budget.
	client.PostJSON("/large", underLongKey(64<<10, 320)).AssertOK()
	client.PostJSON("/unlimited", underLongKey(64<<10, 320)).AssertOK()

	// Lowering Limits.Body tightens the JSON key budget (64 KiB -> 640 KiB keys).
	client.PostJSON("/tight", underLongKey(16<<10, 50)).AssertStatus(http.StatusRequestEntityTooLarge)
	client.PostJSON("/tight", underLongKey(16<<10, 30)).AssertOK()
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

func TestAMultipartBodyIsHeldToTheUploadLimitOnlyWhileReadAsAForm(t *testing.T) {
	limits := web.Limits{Body: 100, Uploads: 10_000}
	readsRest := func(r *web.Request) *web.Response {
		rest, err := io.ReadAll(r.Body)
		if err != nil {
			return web.Fail(err)
		}

		return web.Text(strconv.Itoa(len(rest)))
	}
	wrapsBody := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		r.Body = io.NopCloser(r.Body)

		return next(r)
	})
	client := serve(t, func(route *routing.Router) {
		route.Limits(limits).Handle("POST /standard", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			fmt.Fprint(w, len(raw))
		}))
		route.Post("/rest", readsRest).Limits(limits)
		route.Middleware(wrapsBody).Post("/wrapped", say("stored")).Limits(limits)
	})

	client.PostBody("/standard", "multipart/form-data; boundary=x", bytes.Repeat([]byte("x"), 1000)).
		AssertStatus(http.StatusRequestEntityTooLarge)
	client.PostBody("/standard", "multipart/form-data; boundary=x", bytes.Repeat([]byte("x"), 100)).
		AssertOK().
		AssertSee("100")

	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("note", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	form.Write(bytes.Repeat([]byte("x"), 1000))
	client.PostBody("/rest", writer.FormDataContentType(), form.Bytes()).
		AssertStatus(http.StatusRequestEntityTooLarge)

	client.Upload("/wrapped", nil, webtest.File{Field: "photo", Name: "photo.png", Content: bytes.Repeat([]byte("x"), 5000)}).
		AssertOK()
}
