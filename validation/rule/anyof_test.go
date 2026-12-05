package rule_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

func TestAnyOf(t *testing.T) {
	type contactForm struct {
		Contact string `json:"contact"`
		Other   string `json:"other"`
	}

	validate := func(f *contactForm, rules ...validation.Rule) map[string][]string {
		t.Helper()
		errs, err := validation.Validate(t.Context(), f, rule.Field(&f.Contact, rules...))
		if err != nil {
			t.Fatalf("Validate(%+v) failed: %v", *f, err)
		}
		got := map[string][]string{}
		for _, field := range errs {
			got[field.Field] = field.Messages
		}

		return got
	}

	t.Run("email or phone passes either and fails neither with any_of message", func(t *testing.T) {
		contactRule := rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.Regex(`^\+[1-9][0-9]{7,14}$`)},
		)

		if got := validate(&contactForm{Contact: "taylor@laravel.com"}, contactRule); len(got) != 0 {
			t.Errorf("valid email failed: %v", got)
		}
		if got := validate(&contactForm{Contact: "+15551234567"}, contactRule); len(got) != 0 {
			t.Errorf("valid phone failed: %v", got)
		}
		got := validate(&contactForm{Contact: "not-a-contact"}, contactRule)
		want := map[string][]string{
			"contact": {"The contact field is invalid."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("invalid contact errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("requires every rule within an alternative to pass", func(t *testing.T) {
		r := rule.AnyOf(
			[]validation.Rule{rule.Email, rule.EndsWith("@laravel.com")},
			[]validation.Rule{rule.StartsWith("+1"), rule.Min(10)},
		)

		if got := validate(&contactForm{Contact: "taylor@laravel.com"}, r); len(got) != 0 {
			t.Errorf("matching first alternative failed: %v", got)
		}
		if got := validate(&contactForm{Contact: "+15551234567"}, r); len(got) != 0 {
			t.Errorf("matching second alternative failed: %v", got)
		}
		for _, value := range []string{"taylor@example.com", "+1555"} {
			got := validate(&contactForm{Contact: value}, r)
			want := map[string][]string{"contact": {"The contact field is invalid."}}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("partial match %q errors differ (-want +got):\n%s", value, diff)
			}
		}
	})

	t.Run("custom message replaces default any_of message", func(t *testing.T) {
		r := rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.Regex(`^\+[1-9][0-9]{7,14}$`)},
		).Message("Provide a valid email or phone for :attribute.")

		got := validate(&contactForm{Contact: "bad"}, r)
		want := map[string][]string{
			"contact": {"Provide a valid email or phone for contact."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("custom message errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("skipped when blank without Required and reports only required with Required", func(t *testing.T) {
		r := rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.Regex(`^\+[1-9][0-9]{7,14}$`)},
		)

		if got := validate(&contactForm{Contact: ""}, r); len(got) != 0 {
			t.Errorf("blank value failed without Required: %v", got)
		}
		got := validate(&contactForm{Contact: ""}, rule.Required, r)
		want := map[string][]string{
			"contact": {"The contact field is required."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("blank value with Required errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("resolves sibling field references like Same", func(t *testing.T) {
		pass := contactForm{Contact: "match", Other: "match"}
		if got := validate(&pass, rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.Same(&pass.Other)},
		)); len(got) != 0 {
			t.Errorf("matching Same alternative failed: %v", got)
		}

		fail := contactForm{Contact: "different", Other: "match"}
		got := validate(&fail, rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.Same(&fail.Other)},
		))
		want := map[string][]string{"contact": {"The contact field is invalid."}}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("non-matching Same alternative errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("expands When inside alternatives", func(t *testing.T) {
		strict := rule.AnyOf(
			[]validation.Rule{rule.When(true, rule.Email)},
		)
		if got := validate(&contactForm{Contact: "taylor@laravel.com"}, strict); len(got) != 0 {
			t.Errorf("When(true) matching value failed: %v", got)
		}
		got := validate(&contactForm{Contact: "not-an-email"}, strict)
		want := map[string][]string{"contact": {"The contact field is invalid."}}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("When(true) non-matching errors differ (-want +got):\n%s", diff)
		}

		relaxed := rule.AnyOf(
			[]validation.Rule{rule.Email},
			[]validation.Rule{rule.When(false, rule.Min(10))},
		)
		if got := validate(&contactForm{Contact: "x"}, relaxed); len(got) != 0 {
			t.Errorf("When(false) empty alternative should pass, got: %v", got)
		}
	})

	t.Run("propagates non-failure errors", func(t *testing.T) {
		boom := errors.New("database down")
		f := contactForm{Contact: "value"}
		_, err := validation.Validate(t.Context(), &f, rule.Field(&f.Contact, rule.AnyOf(
			[]validation.Rule{rule.Func(func(context.Context, validation.Field) error { return boom })},
			[]validation.Rule{rule.Min(1)},
		)))
		if !errors.Is(err, boom) {
			t.Errorf("Validate error = %v, want %v", err, boom)
		}
	})

	t.Run("panics when Each is used inside an alternative", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("AnyOf with rule.Each did not panic")
			}
		}()
		_ = rule.AnyOf([]validation.Rule{rule.Each(rule.Required)})
	})
}
