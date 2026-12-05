package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/url"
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

type precognitiveUserForm struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (f *precognitiveUserForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required),
		rule.Field(&f.Email, rule.Required, rule.Email),
	)
}

type forbiddenPrecognitiveForm struct {
	Name string `json:"name"`
}

func (*forbiddenPrecognitiveForm) Authorize(*web.Request) error {
	return &web.Error{Status: http.StatusForbidden, Message: "Forbidden."}
}

func (f *forbiddenPrecognitiveForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Name, rule.Required))
}

func hasVaryToken(header http.Header, token string) bool {
	for _, value := range header.Values("Vary") {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}

	return false
}

func TestHandlePrecognitiveRequests(t *testing.T) {
	created := 0
	plainCreated := 0
	forbiddenCreated := 0

	client := serve(t, settings(), func(route *routing.Router) {
		sessions := middleware.StartSession{Store: session.NewMemoryStore(time.Hour)}

		route.Middleware(sessions, middleware.HandlePrecognitiveRequests{}).Group(func(route *routing.Router) {
			route.Post("/users", func(r *web.Request) *web.Response {
				if _, err := r.Validate[precognitiveUserForm](); err != nil {
					return web.Fail(err)
				}
				created++

				return web.Text("created").WithStatus(http.StatusCreated)
			})

			route.Post("/forbidden", func(r *web.Request) *web.Response {
				if _, err := r.Validate[forbiddenPrecognitiveForm](); err != nil {
					return web.Fail(err)
				}
				forbiddenCreated++

				return web.Text("created").WithStatus(http.StatusCreated)
			})
		})

		route.Middleware(sessions).Post("/plain", func(r *web.Request) *web.Response {
			if _, err := r.Validate[precognitiveUserForm](); err != nil {
				return web.Fail(err)
			}
			plainCreated++

			return web.Text("created").WithStatus(http.StatusCreated)
		})
	}).WithoutRedirects()

	t.Run("valid precognitive request returns 204 without running side effects", func(t *testing.T) {
		created = 0
		res := client.WithHeader("Precognition", "true").
			Post("/users", url.Values{"name": {"Taylor"}, "email": {"taylor@laravel.com"}})

		res.AssertStatus(http.StatusNoContent).
			AssertHeader("Precognition-Success", "true").
			AssertHeader("Precognition", "true")
		if !hasVaryToken(res.Header, "Precognition") {
			t.Errorf("Vary = %q, want it to include Precognition", res.Header.Values("Vary"))
		}
		if created != 0 {
			t.Errorf("created = %d, want 0 (handler side effects must not run)", created)
		}
	})

	t.Run("invalid precognitive request on session web route returns 422 JSON instead of redirect", func(t *testing.T) {
		created = 0
		res := client.WithHeader("Precognition", "true").
			Post("/users", url.Values{"name": {""}, "email": {"not-an-email"}})

		res.AssertStatus(http.StatusUnprocessableEntity).
			AssertHeader("Precognition", "true")
		if !hasVaryToken(res.Header, "Precognition") {
			t.Errorf("Vary = %q, want it to include Precognition", res.Header.Values("Vary"))
		}
		var payload struct {
			Message string              `json:"message"`
			Errors  map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal([]byte(res.Body), &payload); err != nil {
			t.Fatalf("expected JSON 422 body, got %q: %v", res.Body, err)
		}
		if payload.Message == "" || len(payload.Errors["name"]) == 0 || len(payload.Errors["email"]) == 0 {
			t.Errorf("unexpected 422 JSON payload: %+v", payload)
		}
		if created != 0 {
			t.Errorf("created = %d, want 0", created)
		}
	})

	t.Run("Precognition-Validate-Only filters errors to requested fields", func(t *testing.T) {
		created = 0
		res := client.
			WithHeader("Precognition", "true").
			WithHeader("Precognition-Validate-Only", "name").
			Post("/users", url.Values{"name": {"Taylor"}, "email": {"not-an-email"}})

		res.AssertStatus(http.StatusNoContent).
			AssertHeader("Precognition-Success", "true").
			AssertHeader("Precognition", "true")
		if created != 0 {
			t.Errorf("created = %d, want 0", created)
		}

		res = client.
			WithHeader("Precognition", "true").
			WithHeader("Precognition-Validate-Only", "email").
			Post("/users", url.Values{"name": {""}, "email": {"not-an-email"}})

		res.AssertStatus(http.StatusUnprocessableEntity).
			AssertHeader("Precognition", "true")
		var payload struct {
			Message string              `json:"message"`
			Errors  map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal([]byte(res.Body), &payload); err != nil {
			t.Fatalf("expected JSON 422 body, got %q: %v", res.Body, err)
		}
		keys := make([]string, 0, len(payload.Errors))
		for k := range payload.Errors {
			keys = append(keys, k)
		}
		if !slices.Equal(keys, []string{"email"}) {
			t.Errorf("errors keys = %v, want [email]", keys)
		}
		if created != 0 {
			t.Errorf("created = %d, want 0", created)
		}
	})

	t.Run("normal request without Precognition header runs handler and sets Vary", func(t *testing.T) {
		created = 0
		res := client.Post("/users", url.Values{"name": {"Taylor"}, "email": {"taylor@laravel.com"}})

		res.AssertStatus(http.StatusCreated).
			AssertHeaderMissing("Precognition").
			AssertHeaderMissing("Precognition-Success")
		if !hasVaryToken(res.Header, "Precognition") {
			t.Errorf("Vary = %q, want it to include Precognition", res.Header.Values("Vary"))
		}
		if created != 1 {
			t.Errorf("created = %d, want 1", created)
		}
	})

	t.Run("route without middleware ignores Precognition header", func(t *testing.T) {
		plainCreated = 0
		res := client.WithHeader("Precognition", "true").
			Post("/plain", url.Values{"name": {"Taylor"}, "email": {"taylor@laravel.com"}})

		res.AssertStatus(http.StatusCreated).
			AssertHeaderMissing("Precognition").
			AssertHeaderMissing("Precognition-Success")
		if plainCreated != 1 {
			t.Errorf("plainCreated = %d, want 1", plainCreated)
		}
	})

	t.Run("form failing Authorize returns 403 on precognitive request", func(t *testing.T) {
		forbiddenCreated = 0
		res := client.WithHeader("Precognition", "true").
			Post("/forbidden", url.Values{"name": {"Taylor"}})

		res.AssertStatus(http.StatusForbidden).
			AssertHeader("Precognition", "true")
		if forbiddenCreated != 0 {
			t.Errorf("forbiddenCreated = %d, want 0", forbiddenCreated)
		}
	})
}
