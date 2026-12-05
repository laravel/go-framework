package validation_test

import (
	"context"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type contact struct {
	Country string `json:"country"`
	Phone   string `json:"phone"`
}

func (c *contact) Rules() validation.Rules {
	return validation.For(c, rule.Field(&c.Phone, checkCountry{}))
}

type checkCountry struct{}

func (checkCountry) Validate(_ context.Context, f validation.Field) error {
	root := f.Root("country")
	local := f.Other("country")
	if !root.Present || root.Value != "BE" || !local.Present || local.Value != "NL" {
		return f.Fail("Could not read the root and local countries.")
	}
	if f.Root("missing").Present {
		return f.Fail("A missing root field was marked present.")
	}
	return nil
}

func TestNestedRulesReadRootFieldsFromBoundTargets(t *testing.T) {
	form := struct {
		Country string  `json:"country"`
		Contact contact `json:"contact"`
	}{Country: "BE", Contact: contact{Country: "NL", Phone: "123"}}

	failed, err := (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &form})
	if err != nil || len(failed) != 0 {
		t.Fatalf("validation failed: %v, %v", failed, err)
	}
}
