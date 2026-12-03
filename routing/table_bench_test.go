package routing

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.laravel.com/web"
)

func benchmarkDispatch(b *testing.B, register func(*Router), target string) {
	b.Helper()
	rt := New()
	register(rt)
	handler, err := rt.Handler()
	if err != nil {
		b.Fatal(err)
	}
	request := web.NewRequest(httptest.NewRequest(http.MethodGet, target, nil))

	b.ReportAllocs()
	for b.Loop() {
		if res := handler(request); res == nil {
			b.Fatal("no response")
		}
	}
}

func BenchmarkDispatch(b *testing.B) {
	register := func(rt *Router) {
		for i := range 16 {
			rt.Get(fmt.Sprintf("/route/%d", i), func(*web.Request) *web.Response { return web.Text("ok") })
		}
	}

	b.Run("domainless", func(b *testing.B) {
		benchmarkDispatch(b, register, "/route/7")
	})
	b.Run("domains", func(b *testing.B) {
		benchmarkDispatch(b, func(rt *Router) {
			register(rt)
			rt.Domain("admin.example.com").Get("/route/7", func(*web.Request) *web.Response { return web.Text("ok") })
		}, "/route/7")
	})
}

func BenchmarkFind(b *testing.B) {
	mux := http.NewServeMux()
	mux.Handle("GET /users/{id}", &match{route: &Route{}, handler: func(*web.Request) *web.Response { return web.Text("ok") }})
	request := httptest.NewRequest(http.MethodGet, "/users/7", nil)

	b.Run("match", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if matched, _ := find(mux, request); matched == nil {
				b.Fatal("no match")
			}
		}
	})

	notAllowed := httptest.NewRequest(http.MethodPost, "/users/7", nil)
	b.Run("405", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, methods := find(mux, notAllowed); len(methods) == 0 {
				b.Fatal("no methods")
			}
		}
	})
}
