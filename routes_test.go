package laravel_test

import (
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
)

func TestBareRoutesRunNeitherMiddlewareGroup(t *testing.T) {
	r := routes()
	r.Bare = func(route *routing.Router, _ *config.Config) {
		route.Post("/webhooks/stripe", recall)
	}
	client := laraveltest.New(t, laravel.Options{Routes: r}).WithHeader("Sec-Fetch-Site", "cross-site")

	client.Post("/webhooks/stripe", nil).AssertOK().AssertSee("no session").AssertHeaderMissing("Set-Cookie")
	client.Post("/api/webhooks/stripe", nil).AssertNotFound()
}
