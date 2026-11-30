package laraveltest_test

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

func orders() laravel.Options {
	return laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Post("/orders", func(r *web.Request) *web.Response {
			coupon, _ := r.Session().Value[string]("coupon")
			r.Session().Forget("coupon")

			return web.Redirect("/orders").With("status", "Order placed with "+coupon)
		})
		route.Get("/cart", func(r *web.Request) *web.Response {
			items, _ := r.Session().Value[int]("cart.items")
			coupon, _ := r.Session().Value[string]("coupon")

			return web.Text(fmt.Sprintf("items=%d coupon=%s", items, coupon))
		})
		route.Post("/login", func(r *web.Request) *web.Response {
			r.Session().Regenerate()

			return web.NoContent()
		})
	}}}
}

func TestWithSessionStartsARequestWithSessionData(t *testing.T) {
	for _, encrypt := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypt=%v", encrypt), func(t *testing.T) {
			options := orders()
			options.Config = laraveltest.Config()
			options.Config.Session.Encrypt = encrypt
			client := laraveltest.New(t, options)

			client.WithSession(map[string]any{"coupon": "WELCOME10", "cart.items": 3}).
				Post("/orders", nil).
				AssertSessionHas("status", "Order placed with WELCOME10").
				AssertSessionMissing("coupon")

			client.Get("/cart").AssertSee("items=3 coupon=")
		})
	}
}

func TestWithSessionKeepsUpWhenTheSessionIsRegenerated(t *testing.T) {
	client := laraveltest.New(t, orders())

	client.WithSession(map[string]any{"coupon": "WELCOME10"})
	client.Post("/login", nil).AssertNoContent()

	client.Get("/cart").AssertSee("coupon=WELCOME10")
}

func TestWithSessionUsesTheTravelledClock(t *testing.T) {
	client := laraveltest.New(t, orders())

	client.TravelTo(time.Date(2030, time.March, 4, 9, 0, 0, 0, time.UTC))
	client.WithSession(map[string]any{"coupon": "WELCOME10", "cart.items": 3})

	client.Get("/cart").AssertOK().AssertSee("items=3 coupon=WELCOME10")
}

type noteForm struct {
	Body string `json:"body"`
}

func (f *noteForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Body, rule.Required))
}

func TestTheInAssertionsCheckTheNamedBag(t *testing.T) {
	options := laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Post("/notes", func(r *web.Request) *web.Response {
			if _, err := r.ValidateIn[noteForm]("note"); err != nil {
				return web.Fail(err)
			}

			return web.Redirect("/")
		})
		route.Get("/", func(*web.Request) *web.Response { return web.Text("home") })
	}}}

	client := laraveltest.New(t, options)
	client.Post("/notes", url.Values{"body": {"Hello"}}).AssertValidIn("note").AssertValid()
	client.Post("/notes", url.Values{}).
		AssertInvalidIn("note", "body").
		AssertInvalidMessageIn("note", "body", "is required").
		AssertValid("body")

	failing := &recorder{TB: t}
	laraveltest.New(failing, options).Post("/notes", url.Values{}).
		AssertValidIn("note").
		AssertValidIn("note", "body").
		AssertInvalidMessage("body", "is required").
		AssertInvalidMessageIn("note", "body", "too long")
	if len(failing.failures) != 4 {
		t.Errorf("the assertions reported %d failures, want 4: %q", len(failing.failures), failing.failures)
	}
}

func TestNewBrowserHasASessionOfItsOwnInTheSameApplication(t *testing.T) {
	first := laraveltest.New(t, orders())
	second := first.NewBrowser()

	first.WithSession(map[string]any{"coupon": "FIRST", "cart.items": 1})
	second.WithSession(map[string]any{"coupon": "SECOND", "cart.items": 2})

	first.Get("/cart").AssertSee("items=1 coupon=FIRST")
	second.Get("/cart").AssertSee("items=2 coupon=SECOND")

	first.TravelTo(time.Date(2030, time.March, 4, 9, 0, 0, 0, time.UTC))
	if got := date.Now(second.Context()); got.Year() != 2030 {
		t.Errorf("the second browser's application reads %s, want the first's travelled time", got)
	}
}
