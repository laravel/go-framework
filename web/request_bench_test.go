package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.laravel.com/web"
)

// BenchmarkRequestRoute measures the cost of the private route copy that keeps
// a handler from changing the shared route table. A request that never calls
// Route pays nothing; this measures one call that has to copy a route.
func BenchmarkRequestRoute(b *testing.B) {
	r := web.NewRequest(httptest.NewRequest(http.MethodGet, "/users/7", nil))
	shared := web.Route{
		Name:       "users.show",
		Methods:    []string{"GET", "HEAD"},
		Middleware: []string{"web.auth"},
		Fields:     map[string]string{"user": "id"},
	}

	b.ReportAllocs()
	for b.Loop() {
		r.SetRoute(shared)
		_ = r.Route()
	}
}
