package web_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type checkRuleRequest struct {
	want   *web.Request
	called *bool
}

func (c checkRuleRequest) Validate(ctx context.Context, f validation.Field) error {
	*c.called = true
	r, ok := web.RequestFrom(ctx)
	if !ok || r != c.want {
		return f.Fail("The rule did not receive the current request.")
	}
	return nil
}

func TestValidationRulesCanReadTheRequest(t *testing.T) {
	if r, ok := web.RequestFrom(t.Context()); ok || r != nil {
		t.Fatal("an unrelated context should not carry a request")
	}

	c := client(t, func(r *web.Request) *web.Response {
		var form struct {
			Name string `json:"name"`
		}
		var called bool
		rules := rule.Field(&form.Name, rule.Required, checkRuleRequest{want: r, called: &called})
		validate := r.ValidateInto
		if r.Method == http.MethodGet {
			validate = r.QueryInto
		}
		if err := validate(&form, rules); err != nil {
			return web.Fail(err)
		}
		if !called || form.Name != "Taylor" {
			return web.Text("the rule was not applied to the submitted name")
		}
		return web.Text("validated")
	})

	c.Post("/", url.Values{"name": {"Taylor"}}).AssertOK().AssertSee("validated")
	c.Get("/?name=Taylor").AssertOK().AssertSee("validated")
}
