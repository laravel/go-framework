package routing_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type registration struct {
	Email    string    `json:"email"`
	Age      int       `json:"age"`
	Contacts []contact `json:"contacts"`
}

type contact struct {
	Email string `json:"email"`
}

func (f *contact) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Email, rule.Required, rule.Email))
}

func (registration) Authorize(r *web.Request) error {
	if r.Header.Get("Deny") != "" {
		return web.Errorf(http.StatusForbidden, "Forbidden")
	}
	return nil
}

func (f *registration) Rules(r *web.Request) (validation.Rules, error) {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Age, rule.When(!r.IsPrecognitive(), rule.Required)),
	), nil
}

func TestPrecognition(t *testing.T) {
	writes := 0
	client := serve(t, func(route *routing.Router) {
		route.Post("/users", func(r *web.Request) *web.Response {
			if _, err := r.Validate[registration](); err != nil {
				return web.Fail(err)
			}
			writes++
			return web.Text("saved").WithHeader("Vary", "Origin")
		}).Precognitive()
		route.Post("/plain", func(r *web.Request) *web.Response {
			writes++
			return web.NoContent()
		})
		route.Delete("/users", func(r *web.Request) *web.Response {
			writes++
			return web.NoContent()
		}).Precognitive()
	})
	probe := client.WithPrecognition()
	input := map[string]any{
		"email":    "a@example.com",
		"age":      "bad",
		"contacts": []contact{{Email: "bad"}, {Email: "bad"}},
	}
	const only = "Precognition-Validate-Only"
	for _, fields := range []string{"email", "", "contacts.*", "unknown"} {
		probe.WithHeader(only, fields).PostJSON("/users", input).
			AssertSuccessfulPrecognition().
			AssertHeader("Vary", "Precognition").
			AssertNothingReported()
	}
	probe.WithHeader(only, "contacts.*.email").PostJSON("/users", input).
		AssertStatus(422).
		AssertInvalid("contacts.0.email", "contacts.1.email").
		AssertValid("age").
		AssertHeader("Precognition", "true").
		AssertHeaderMissing("Precognition-Success")
	probe.WithHeader(only, "age,contacts.1.email").PostJSON("/users", input).
		AssertInvalid("age", "contacts.1.email").
		AssertValid("contacts.0.email")
	probe.WithHeader("Deny", "true").PostJSON("/users", input).
		AssertForbidden().
		AssertHeader("Precognition", "true").
		AssertHeaderMissing("Precognition-Success")
	probe.PostJSON("/plain", input).AssertStatus(400).AssertHeaderMissing("Precognition")
	probe.Delete("/users?email=bad").AssertStatus(400).AssertHeaderMissing("Precognition-Success")
	probe.PostJSON("/users", map[string]any{"email": "a@example.com"}).AssertSuccessfulPrecognition()
	client.WithHeader(only, "email").WithHeader("Accept", "application/json").PostJSON("/users", input).
		AssertStatus(422).
		AssertInvalid("age")
	if writes != 0 {
		t.Fatalf("wrote %d times before submission", writes)
	}
	res := client.PostJSON("/users", map[string]any{"email": "a@example.com", "age": 34}).
		AssertOK().
		AssertHeaderMissing("Precognition")
	if writes != 1 || !slices.Equal(res.Header.Values("Vary"), []string{"Origin", "Precognition"}) {
		t.Fatalf("writes=%d, vary=%v", writes, res.Header.Values("Vary"))
	}
}

func TestPrecognitionRespectsListLimitsWhenOnlyItemsAreSelected(t *testing.T) {
	client := serve(t, func(route *routing.Router) {
		route.Post("/tags", func(r *web.Request) *web.Response {
			var f struct {
				IDs []int `json:"ids"`
			}
			err := r.ValidateInto(&f, rule.Field(&f.IDs,
				rule.Bail, rule.Message(rule.Max(2), "Too many tags."),
				rule.Each(rule.Min(1), rule.Exists("tags", "id")),
			))
			if err != nil {
				return web.Fail(err)
			}
			return web.NoContent()
		}).Precognitive()
	})
	probe := client.WithPrecognition().WithHeader("Precognition-Validate-Only", "ids.*")
	probe.PostJSON("/tags", map[string]any{"ids": []int{1, 2, 3}}).AssertSuccessfulPrecognition()
	probe.PostJSON("/tags", map[string]any{"ids": []int{1, 2, 0}}).AssertInvalid("ids.2").AssertValid("ids")
}

func TestPrecognitionSkipsUnselectedRules(t *testing.T) {
	lookups := 0
	client := serve(t, func(route *routing.Router) {
		route.Post("/users", func(r *web.Request) *web.Response {
			var f registration
			err := r.ValidateInto(&f, rule.Field(&f.Email, rule.Func(func(context.Context, validation.Field) error {
				lookups++
				return nil
			})))
			if err != nil {
				return web.Fail(err)
			}

			return web.Text("saved")
		}).Precognitive()
	}).WithPrecognition()
	input := map[string]any{"email": "a@example.com", "age": 34}
	client.WithHeader("Precognition-Validate-Only", "age").PostJSON("/users", input).AssertSuccessfulPrecognition()
	if lookups != 0 {
		t.Fatal("validating age looked up the email")
	}
	client.PostJSON("/users", input).AssertSuccessfulPrecognition()
	if lookups != 1 {
		t.Fatalf("full validation made %d lookups", lookups)
	}
}

func TestPrecognitionRequiresEveryJoinedCheckToPass(t *testing.T) {
	client := serve(t, func(route *routing.Router) {
		route.Post("/users", func(r *web.Request) *web.Response {
			var account contact
			var profile struct {
				Name string `json:"name"`
			}
			err := errors.Join(r.ValidateInto(&account), r.ValidateInto(&profile, rule.Field(&profile.Name, rule.Required)))
			if err != nil {
				return web.Fail(fmt.Errorf("registration: %w", err))
			}

			return web.Text("saved")
		}).Precognitive()
	}).WithPrecognition()

	client.PostJSON("/users", map[string]string{"email": "a@example.com"}).
		AssertStatus(422).
		AssertInvalid("name").
		AssertHeaderMissing("Precognition-Success")
	client.PostJSON("/users", map[string]string{"email": "bad", "name": "Ada"}).
		AssertStatus(422).
		AssertInvalid("email")
	client.PostJSON("/users", map[string]string{"email": "a@example.com", "name": "Ada"}).
		AssertSuccessfulPrecognition().
		AssertNothingReported()
}

func TestPrecognitionPreservesFlash(t *testing.T) {
	client := serve(t, func(route *routing.Router) {
		route = route.Middleware(middleware.StartSession{Store: session.NewMemoryStore(time.Hour)}, middleware.ValidateCSRFToken{})
		route.Get("/start", func(r *web.Request) *web.Response {
			r.Session().Flash("notice", "saved")
			return web.NoContent()
		})
		route.Precognitive().Group(func(route *routing.Router) {
			route.Post("/edit", func(r *web.Request) *web.Response {
				if !r.IsAttemptingPrecognition() || !r.IsPrecognitive() || r.Session().Get("notice") != "saved" {
					return web.Abort(400)
				}
				r.Session().Put("notice", "changed")
				var f registration
				if err := r.ValidateInto(&f, rule.Field(&f.Email, rule.Required)); err != nil {
					return web.Fail(err)
				}
				return web.Text("saved")
			})
		})
		route.Get("/notice", func(r *web.Request) *web.Response { return web.JSON(r.Session().Get("notice")) })
	})
	client.Get("/start").AssertNoContent().AssertCookiePresent("XSRF-TOKEN")
	client.WithPrecognition().WithHeader("Sec-Fetch-Site", "cross-site").PostJSON("/edit", nil).
		AssertStatus(403).
		AssertHeader("X-CSRF-Error", "token-mismatch")
	client.WithHeader("Precognition", "true").PostJSON("/edit", map[string]string{}).
		AssertStatus(422).
		AssertCookieMissing("XSRF-TOKEN").
		AssertInvalid("email")
	client.WithPrecognition().PostJSON("/edit", map[string]string{"email": "a@example.com"}).
		AssertSuccessfulPrecognition().
		AssertCookieMissing("XSRF-TOKEN")
	client.Get("/notice").AssertJSON("saved")
}

func TestPrecognitionMatchesLargeWildcardValidateOnlyWithoutRegexAmplification(t *testing.T) {
	client := serve(t, func(route *routing.Router) {
		route.Post("/register", func(r *web.Request) *web.Response {
			var f registration
			if err := r.ValidateInto(&f,
				rule.Field(&f.Email, rule.Required, rule.Email),
				rule.Field(&f.Age, rule.Required, rule.Min(18)),
			); err != nil {
				return web.Fail(err)
			}

			return web.Text("saved")
		}).Precognitive()
	})

	large := strings.Repeat("z*,", 50_000) + "contacts.*.email"
	client.WithPrecognition().
		WithHeader("Precognition-Validate-Only", large).
		PostJSON("/register", map[string]any{
			"email":    "bad",
			"age":      5,
			"contacts": []map[string]any{{"email": "not-an-email"}},
		}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("contacts.0.email").
		AssertValid("email", "age")

	// Wildcards match one or more non-dot runes and treat regex syntax literally.
	client.WithPrecognition().
		WithHeader("Precognition-Validate-Only", "contacts.**email,e*l").
		PostJSON("/register", map[string]any{
			"email":    "bad",
			"age":      5,
			"contacts": []map[string]any{{"email": "not-an-email"}},
		}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("email").
		AssertValid("age", "contacts.0.email")
}
