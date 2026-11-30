package rule_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/laraveltest"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type item struct {
	SKU      string   `json:"sku"`
	Quantity int      `json:"quantity"`
	Price    float64  `json:"price"`
	Cost     float64  `json:"cost"`
	Tags     []string `json:"tags"`
}

type status int

const (
	draft status = iota
	published
)

func (s status) String() string {
	return [...]string{"Draft", "Published"}[s]
}

type plan int

const (
	basic plan = iota
	pro
)

func (p plan) MarshalText() ([]byte, error) {
	return []byte([...]string{"basic", "pro"}[p]), nil
}

type order struct {
	Name         string            `json:"name"`
	Bio          *string           `json:"bio"`
	Age          int               `json:"age"`
	Agree        bool              `json:"agree"`
	Tags         []string          `json:"tags"`
	Items        []item            `json:"items"`
	Delivery     string            `json:"delivery"`
	Street       string            `json:"street"`
	Password     string            `json:"password"`
	StartsOn     string            `json:"starts_on"`
	EndsOn       string            `json:"ends_on"`
	Email        string            `json:"email"`
	Anything     any               `json:"anything"`
	Minimum      int               `json:"minimum"`
	Maximum      int               `json:"maximum"`
	Confirmation string            `json:"password_confirmation"`
	Status       status            `json:"status"`
	Plan         plan              `json:"plan"`
	FirstName    string            `json:"firstName"`
	Preferences  map[string]string `json:"preferences"`
}

// orderRules builds Rules for an order struct with validation.For.
func orderRules(build func(o *order) []validation.FieldRules) validation.Rules {
	var o order

	return validation.For(&o, build(&o)...)
}

// validate returns each failing field's messages for an order.
func validate(t *testing.T, rules validation.Rules, data map[string]any) map[string][]string {
	t.Helper()

	return validateAs(t, reflect.TypeFor[order](), rules, data)
}

// validateAs validates data against typ (and optional explicit rules).
func validateAs(t *testing.T, typ reflect.Type, rules validation.Rules, data map[string]any) map[string][]string {
	t.Helper()

	failed, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{Data: data, Type: typ})
	if err != nil {
		t.Fatal(err)
	}

	got := map[string][]string{}
	for _, field := range failed {
		got[field.Field] = field.Messages
	}

	return got
}

// validateTarget validates data against a bound struct pointer target.
func validateTarget(t *testing.T, target any, data map[string]any) map[string][]string {
	t.Helper()

	failed, err := validation.Validator{}.Validate(t.Context(), validation.Input{Data: data, Target: target})
	if err != nil {
		t.Fatal(err)
	}

	got := map[string][]string{}
	for _, field := range failed {
		got[field.Field] = field.Messages
	}

	return got
}

func TestRules(t *testing.T) {
	for _, test := range []struct {
		name  string
		rules validation.Rules
		data  map[string]any
		want  map[string][]string
	}{
		{
			name: "required fails missing, null, and blank values",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Name, rule.Required),
					rule.Field(&o.Bio, rule.Required),
					rule.Field(&o.Email, rule.Required),
				}
			}),
			data: map[string]any{"bio": nil, "email": "   "},
			want: map[string][]string{
				"name":  {"The name field is required."},
				"bio":   {"The bio field is required."},
				"email": {"The email field is required."},
			},
		},
		{
			name: "required passes zero and false",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Age, rule.Required),
					rule.Field(&o.Agree, rule.Required),
				}
			}),
			data: map[string]any{"age": 0.0, "agree": false},
			want: map[string][]string{},
		},
		{
			name: "other rules skip a missing or null field",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Bio, rule.Max(3)),
					rule.Field(&o.Email, rule.Email),
				}
			}),
			data: map[string]any{"bio": nil},
			want: map[string][]string{},
		},
		{
			name: "max measures text in characters, not bytes",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Name, rule.Max(5))}
			}),
			data: map[string]any{"name": "héllo"},
			want: map[string][]string{},
		},
		{
			name: "max measures a number field by its value, even from a form",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Age, rule.Max(120)),
					rule.Field(&o.Name, rule.Max(2)),
				}
			}),
			data: map[string]any{"age": "150", "name": "150"},
			want: map[string][]string{
				"age":  {"The age field must not be greater than 120."},
				"name": {"The name field must not be greater than 2 characters."},
			},
		},
		{
			name: "min counts a list's items",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Tags, rule.Min(2))}
			}),
			data: map[string]any{"tags": []any{"go"}},
			want: map[string][]string{"tags": {"The tags field must have at least 2 items."}},
		},
		{
			name: "a field of type any is measured by its value",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Anything, rule.Max(3))}
			}),
			data: map[string]any{"anything": 10.0},
			want: map[string][]string{"anything": {"The anything field must not be greater than 3."}},
		},
		{
			name: "each over no items checks nothing",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Tags, rule.Each(rule.Required))}
			}),
			data: map[string]any{},
			want: map[string][]string{},
		},
		{
			name: "every rule that fails reports, until a presence rule fails",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Name, rule.Min(5), rule.Alpha),
					rule.Field(&o.Email, rule.Required, rule.Email),
				}
			}),
			data: map[string]any{"name": "ab1"},
			want: map[string][]string{
				"name":  {"The name field must be at least 5 characters.", "The name field must only contain letters."},
				"email": {"The email field is required."},
			},
		},
		{
			name: "bail stops at the field's first failure",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Name, rule.Bail, rule.Min(5), rule.Alpha)}
			}),
			data: map[string]any{"name": "ab1"},
			want: map[string][]string{"name": {"The name field must be at least 5 characters."}},
		},
		{
			name: "when applies rules only when true, including bail",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Street, rule.When(true, rule.Required)),
					rule.Field(&o.Name, rule.When(false, rule.Bail), rule.Min(5), rule.Alpha),
					rule.Field(&o.Email, rule.When(false, rule.Required)),
				}
			}),
			data: map[string]any{"name": "ab1"},
			want: map[string][]string{
				"street": {"The street field is required."},
				"name":   {"The name field must be at least 5 characters.", "The name field must only contain letters."},
			},
		},
		{
			name: "confirmed compares with the _confirmation field",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Password, rule.Confirmed)}
			}),
			data: map[string]any{"password": "secret", "password_confirmation": "secrets"},
			want: map[string][]string{"password": {"The password field confirmation does not match."}},
		},
		{
			name: "distinct marks every repeated item",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Tags, rule.Each(rule.Distinct))}
			}),
			data: map[string]any{"tags": []any{"go", "php", "go"}},
			want: map[string][]string{
				"tags.0": {"The tags.0 field has a duplicate value."},
				"tags.2": {"The tags.2 field has a duplicate value."},
			},
		},
		{
			name: "in checks every item of a list",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Tags, rule.In("go", "rust"))}
			}),
			data: map[string]any{"tags": []any{"go", "php"}},
			want: map[string][]string{"tags": {"The selected tags is invalid."}},
		},
		{
			name: "in compares a number with its value, not its String method",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Status, rule.In(draft, published))}
			}),
			data: map[string]any{"status": 1.0},
			want: map[string][]string{},
		},
		{
			name: "in compares a value that marshals as text with its text",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Plan, rule.In(basic, pro))}
			}),
			data: map[string]any{"plan": "pro"},
			want: map[string][]string{},
		},
		{
			name: "dates compare with another field's",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.EndsOn, rule.Date, rule.After(&o.StartsOn))}
			}),
			data: map[string]any{"starts_on": "2026-03-01", "ends_on": "2026-02-28"},
			want: map[string][]string{"ends_on": {"The ends on field must be a date after starts on."}},
		},
		{
			name: "date rejects a day that doesn't exist",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.StartsOn, rule.Date)}
			}),
			data: map[string]any{"starts_on": "2026-02-29"},
			want: map[string][]string{"starts_on": {"The starts on field must be a valid date."}},
		},
		{
			name: "gte compares numbers by value",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Maximum, rule.GTE(&o.Minimum))}
			}),
			data: map[string]any{"minimum": "10", "maximum": "9"},
			want: map[string][]string{"maximum": {"The maximum field must be greater than or equal to 10."}},
		},
		{
			name: "email rejects a display name",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Email, rule.Email)}
			}),
			data: map[string]any{"email": "Taylor <taylor@example.com>"},
			want: map[string][]string{"email": {"The email field must be a valid email address."}},
		},
		{
			name: "starts with lists the prefixes",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Name, rule.StartsWith("+1", "+44"))}
			}),
			data: map[string]any{"name": "+33 1"},
			want: map[string][]string{"name": {"The name field must start with one of the following: +1, +44."}},
		},
		{
			name: "decimal counts places",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Anything, rule.Decimal(2))}
			}),
			data: map[string]any{"anything": "9.9"},
			want: map[string][]string{"anything": {"The anything field must have 2 decimal places."}},
		},
		{
			name: "numeric fails text that isn't a finite number",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Anything, rule.Numeric),
					rule.Field(&o.Name, rule.Numeric),
				}
			}),
			data: map[string]any{"anything": "Infinity", "name": "NaN"},
			want: map[string][]string{
				"anything": {"The anything field must be a number."},
				"name":     {"The name field must be a number."},
			},
		},
		{
			name: "integer passes text with white space around a whole number, as Bind does",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Anything, rule.Integer),
					rule.Field(&o.Name, rule.Integer),
					rule.Field(&o.Email, rule.Integer),
				}
			}),
			data: map[string]any{"anything": " 42", "name": "\t42\n", "email": "4 2"},
			want: map[string][]string{"email": {"The email field must be an integer."}},
		},
		{
			name: "integer fails leading zeros and numbers past int64, as PHP's filter_var does",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Tags, rule.Each(rule.Integer))}
			}),
			data: map[string]any{"tags": []any{"0", "-0", "+42", "-7", "042", "00", "-042", 1e20, 42.0}},
			want: map[string][]string{
				"tags.4": {"The tags.4 field must be an integer."},
				"tags.5": {"The tags.5 field must be an integer."},
				"tags.6": {"The tags.6 field must be an integer."},
				"tags.7": {"The tags.7 field must be an integer."},
			},
		},
		{
			name: "a camel case path reads as lowercase words",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.FirstName, rule.Required),
					rule.Field(&o.StartsOn, rule.Required),
				}
			}),
			data: map[string]any{},
			want: map[string][]string{
				"firstName": {"The first name field is required."},
				"starts_on": {"The starts on field is required."},
			},
		},
		{
			name: "allowed keys fails a key it doesn't list",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Preferences, rule.AllowedKeys("theme", "locale"))}
			}),
			data: map[string]any{"preferences": map[string]any{"theme": "dark", "admin": "1"}},
			want: map[string][]string{"preferences": {"The preferences field must only contain the following keys: theme, locale."}},
		},
		{
			name: "required keys fails without every key, and allowed keys passes a subset",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Preferences, rule.AllowedKeys("theme", "locale"), rule.RequiredKeys("theme"))}
			}),
			data: map[string]any{"preferences": map[string]any{"locale": "en"}},
			want: map[string][]string{"preferences": {"The preferences field must contain entries for: theme."}},
		},
		{
			name: "a prohibited rule that fails doesn't stop the field's later rules",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Email, rule.Prohibited, rule.Email),
					rule.Field(&o.Password, rule.Missing, rule.Email),
				}
			}),
			data: map[string]any{"email": "abc", "password": "abc"},
			want: map[string][]string{
				"email":    {"The email field is prohibited.", "The email field must be a valid email address."},
				"password": {"The password field must be missing."},
			},
		},
		{
			name: "a field shows each message once",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{
					rule.Field(&o.Name, rule.Max(3), rule.Max(3)),
					rule.Field(&o.Tags, rule.Each(rule.Max(3), rule.Max(3))),
				}
			}),
			data: map[string]any{"name": "Taylor", "tags": []any{"toolong"}},
			want: map[string][]string{
				"name":   {"The name field must not be greater than 3 characters."},
				"tags.0": {"The tags.0 field must not be greater than 3 characters."},
			},
		},
		{
			name: "accepted passes a checked box",
			rules: orderRules(func(o *order) []validation.FieldRules {
				return []validation.FieldRules{rule.Field(&o.Agree, rule.Accepted)}
			}),
			data: map[string]any{"agree": "on"},
			want: map[string][]string{},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if diff := cmp.Diff(test.want, validate(t, test.rules, test.data)); diff != "" {
				t.Errorf("errors differ (-want +got):\n%s", diff)
			}
		})
	}
}

type orderedItem struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
}

func (i *orderedItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.Quantity, rule.Min(1)),
		rule.Field(&i.SKU, rule.Required),
	)
}

type orderedOrder struct {
	Name  string        `json:"name"`
	Items []orderedItem `json:"items"`
	Email string        `json:"email"`
}

func (o *orderedOrder) Rules() validation.Rules {
	return validation.For(o,
		rule.Field(&o.Email, rule.Required),
		rule.Field(&o.Name, rule.Required),
	)
}

func TestFieldsAreOrderedLikeTheStruct(t *testing.T) {
	items := make([]any, 11)
	for i := range items {
		items[i] = map[string]any{"quantity": 0.0}
	}
	failed, err := validation.Validator{}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"items": items},
		Type: reflect.TypeFor[orderedOrder](),
	})
	if err != nil {
		t.Fatal(err)
	}

	var paths []string
	for _, field := range failed {
		paths = append(paths, field.Field)
	}
	// items.10 follows items.9, and quantity follows sku as in the struct.
	want := "name,items.0.sku,items.0.quantity,items.1.sku"
	if got := strings.Join(paths[:4], ","); got != want {
		t.Errorf("fields begin %s, want %s", got, want)
	}
	if got := strings.Join(paths[len(paths)-3:], ","); got != "items.10.sku,items.10.quantity,email" {
		t.Errorf("fields end %s", got)
	}
}

type labeledItem struct {
	SKU  string   `json:"sku"`
	Tags []string `json:"tags"`
}

func (i *labeledItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.SKU, rule.Required.Message("Item #:position needs a SKU.")),
		rule.Field(&i.Tags, rule.Each(rule.Required.Message("Tag #:position can't be blank.")).Label("tag")),
	)
}

type labeledOrder struct {
	Name  string        `json:"name"`
	Items []labeledItem `json:"items"`
	Email string        `json:"email"`
}

func (o *labeledOrder) Rules() validation.Rules {
	return validation.For(o,
		rule.Field(&o.Name, rule.Required.Message("Tell us your name."), rule.Min(3)),
		rule.Field(&o.Email, rule.Required).Label("email address"),
	)
}

func TestMessagesAndLabelsReplaceTheDefaults(t *testing.T) {
	target := &labeledOrder{
		Items: []labeledItem{{}, {Tags: []string{"", "go"}}},
	}
	failed, err := validation.Validator{}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"items": []any{map[string]any{}, map[string]any{"tags": []any{nil, "go"}}}},
		Target: target,
	})
	if err != nil {
		t.Fatal(err)
	}

	want := validation.Errors{
		{Field: "name", Messages: []string{"Tell us your name."}},
		{Field: "items.0.sku", Messages: []string{"Item #1 needs a SKU."}},
		{Field: "items.1.sku", Messages: []string{"Item #2 needs a SKU."}},
		{Field: "items.1.tags.0", Messages: []string{"Tag #1 can't be blank."}},
		{Field: "email", Messages: []string{"The email address field is required."}},
	}
	if diff := cmp.Diff(want, failed); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type importedUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (u *importedUser) Rules() validation.Rules {
	return validation.For(u,
		rule.Field(&u.Name, rule.Required.Message("Every row needs a name.")),
		rule.Field(&u.Email, rule.Required).Label("email address"),
	)
}

func TestAValidatorReadsTheRulesOfItsType(t *testing.T) {
	in := validation.Input{Data: map[string]any{}, Type: reflect.TypeFor[importedUser]()}

	failed, err := validation.Validator{}.Validate(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	want := validation.Errors{
		{Field: "name", Messages: []string{"Every row needs a name."}},
		{Field: "email", Messages: []string{"The email address field is required."}},
	}
	if diff := cmp.Diff(want, failed); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}

	// Explicit Validator.Rules replaces the type's own Rules.
	var u importedUser
	failed, err = validation.Validator{
		Rules: validation.For(&u, rule.Field(&u.Email, rule.Required).Label("work email")),
	}.Validate(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	want = validation.Errors{{Field: "email", Messages: []string{"The work email field is required."}}}
	if diff := cmp.Diff(want, failed); diff != "" {
		t.Errorf("errors with the validator's own rules differ (-want +got):\n%s", diff)
	}
}

func TestAllowedKeysNamesTheUnexpectedKeys(t *testing.T) {
	var o order
	failed, err := validation.Validator{
		Rules: validation.For(&o, rule.Field(&o.Preferences, rule.AllowedKeys("theme").Message("Unknown :attribute: :unexpected."))),
	}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"preferences": map[string]any{"theme": "dark", "admin": "1", "root": "1"}},
		Type: reflect.TypeFor[order](),
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := failed.Messages("preferences"); !slices.Equal(got, []string{"Unknown preferences: admin, root."}) {
		t.Errorf("messages are %q", got)
	}
}

func TestCustomRulesAndRuleMessageWrapper(t *testing.T) {
	reserved := rule.Func(func(_ context.Context, field validation.Field) error {
		if field.String() == "admin" {
			return field.Fail("The :attribute is reserved.")
		}
		return nil
	})
	broken := errors.New("the coupon service is down")
	failing := rule.Func(func(context.Context, validation.Field) error { return broken })

	got := validate(t, orderRules(func(o *order) []validation.FieldRules {
		return []validation.FieldRules{
			rule.Field(&o.Name, reserved),
			rule.Field(&o.Email, rule.Message(reserved, "Pick a different :attribute.")),
		}
	}), map[string]any{"name": "admin", "email": "admin"})
	want := map[string][]string{
		"name":  {"The name is reserved."},
		"email": {"Pick a different email."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}

	var o order
	_, err := validation.Validator{
		Rules: validation.For(&o, rule.Field(&o.Name, failing)),
	}.Validate(t.Context(), validation.Input{Data: map[string]any{"name": "x"}, Type: reflect.TypeFor[order]()})
	if !errors.Is(err, broken) {
		t.Errorf("a rule's own error came back as %v, want it wrapped", err)
	}
}

type plainRules struct {
	Body string `json:"body"`
}

func (plainRules) Rules() map[string][]validation.Rule { return nil }

func TestForAndFormMethodPanics(t *testing.T) {
	expectPanic := func(t *testing.T, want string, fn func()) {
		t.Helper()
		defer func() {
			value := recover()
			if value == nil || !strings.Contains(fmt.Sprint(value), want) {
				t.Errorf("recovered %v, want panic containing %q", value, want)
			}
		}()
		fn()
	}

	t.Run("wrong Rules return type panics", func(t *testing.T) {
		expectPanic(t, "func (*rule_test.plainRules) Rules() validation.Rules", func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{Type: reflect.TypeFor[plainRules](), Data: map[string]any{}})
		})
	})

	t.Run("nil target panics", func(t *testing.T) {
		expectPanic(t, "non-nil pointer to a struct", func() {
			var o *order
			_ = validation.For(o)
		})
	})

	t.Run("non-struct target panics", func(t *testing.T) {
		expectPanic(t, "pointer to a struct", func() {
			x := 42
			_ = validation.For(&x)
		})
	})

	t.Run("pointer to another variable panics", func(t *testing.T) {
		expectPanic(t, "does not point to a field", func() {
			var o order
			other := "hello"
			_ = validation.For(&o, rule.Field(&other, rule.Required))
		})
	})

	t.Run("pointer to unexported or skipped field panics", func(t *testing.T) {
		type secret struct {
			hidden  string
			Skipped string `json:"-"`
		}
		expectPanic(t, "unexported or json:\"-\" field", func() {
			var s secret
			_ = validation.For(&s, rule.Field(&s.hidden, rule.Required))
		})
		expectPanic(t, "unexported or json:\"-\" field", func() {
			var s secret
			_ = validation.For(&s, rule.Field(&s.Skipped, rule.Required))
		})
	})

	t.Run("pointer reaching through a non-nil pointer struct panics", func(t *testing.T) {
		expectPanic(t, "through pointer field", func() {
			s := shipment{Billing: &address{Country: "US"}}
			_ = validation.For(&s, rule.Field(&s.Note, rule.Same(&s.Billing.Country)))
		})
	})

	t.Run("literal path syntax in a JSON tag panics", func(t *testing.T) {
		type contact struct {
			Email string `json:"email"`
		}
		var form struct {
			Contact contact `json:"billing.contact"`
			Name    string  `json:"name"`
			Heading string  `json:"*"`
		}
		expectPanic(t, `JSON name "billing.contact"`, func() {
			_ = validation.For(&form, rule.Field(&form.Name, rule.Same(&form.Contact.Email)))
		})
		expectPanic(t, `JSON name "*"`, func() {
			_ = validation.For(&form, rule.Field(&form.Heading, rule.Max(20)))
		})
	})

	t.Run("rule.Each on a scalar field panics", func(t *testing.T) {
		expectPanic(t, "requires a slice, array, or map field", func() {
			var o order
			_ = validation.For(&o, rule.Field(&o.Name, rule.Each(rule.Required)))
		})
	})

	t.Run("ambiguous zero-sized fields panic", func(t *testing.T) {
		type flags struct {
			A struct{} `json:"a"`
			B struct{} `json:"b"`
		}
		expectPanic(t, "ambiguous", func() {
			var f flags
			_ = validation.For(&f, rule.Field(&f.A, rule.Required))
		})
	})
}

func TestDistinctChecksALongListQuickly(t *testing.T) {
	tags := make([]any, 20_000)
	for i := range tags {
		tags[i] = strconv.Itoa(i)
	}
	tags[len(tags)-1] = "0"

	done := make(chan map[string][]string, 1)
	go func() {
		done <- validate(t, orderRules(func(o *order) []validation.FieldRules {
			return []validation.FieldRules{rule.Field(&o.Tags, rule.Each(rule.Distinct))}
		}), map[string]any{"tags": tags})
	}()

	select {
	case got := <-done:
		want := map[string][]string{
			"tags.0":     {"The tags.0 field has a duplicate value."},
			"tags.19999": {"The tags.19999 field has a duplicate value."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Distinct took over 10 seconds for 20,000 items")
	}
}

func TestTodayRulesCompareWithTheApplicationsDateInUTC(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{})
	// 23:30 in Chicago is already the 16th in UTC.
	client.TravelTo(time.Date(2026, 3, 15, 23, 30, 0, 0, time.FixedZone("CST", -6*60*60)))

	type schedule struct {
		Later   string `json:"later"`
		From    string `json:"from"`
		Earlier string `json:"earlier"`
		Until   string `json:"until"`
		UntilAt string `json:"until_at"`
		Text    string `json:"text"`
	}
	var s schedule
	rules := validation.For(&s,
		rule.Field(&s.Later, rule.AfterToday),
		rule.Field(&s.From, rule.TodayOrAfter),
		rule.Field(&s.Earlier, rule.BeforeToday),
		rule.Field(&s.Until, rule.TodayOrBefore),
		rule.Field(&s.UntilAt, rule.TodayOrBefore),
		rule.Field(&s.Text, rule.Date, rule.AfterToday),
	)
	data := map[string]any{
		"later":    "2026-03-16",
		"from":     "2026-03-16",
		"earlier":  "2026-03-16",
		"until":    "2026-03-17",
		"until_at": "2026-03-16T01:00:00+02:00",
		"text":     "tomorrow",
	}
	failed, err := validation.Validator{Rules: rules}.Validate(client.Context(), validation.Input{Data: data, Type: reflect.TypeFor[schedule]()})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for field, messages := range failed.All() {
		got[field] = messages
	}
	want := map[string][]string{
		"later":   {"The later field must be a date after today."},
		"earlier": {"The earlier field must be a date before today."},
		"until":   {"The until field must be a date before or equal to today."},
		"text":    {"The text field must be a valid date.", "The text field must be a date after today."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}

	data = map[string]any{"later": "2026-03-17", "from": "2026-03-15", "earlier": "2026-03-15", "until": "2026-03-16"}
	failed, _ = validation.Validator{Rules: rules}.Validate(client.Context(), validation.Input{Data: data, Type: reflect.TypeFor[schedule]()})
	if want := []string{"The from field must be a date after or equal to today."}; !slices.Equal(failed.Messages("from"), want) || len(failed) != 1 {
		t.Errorf("errors = %v, want only from to fail", failed)
	}
}

func TestDateComparisonsNeedTwoValuesOfOneKind(t *testing.T) {
	type rangeInput struct {
		StartsOn string `json:"starts_on"`
		StartsAt string `json:"starts_at"`
		EndsOn   string `json:"ends_on"`
		EndsAt   string `json:"ends_at"`
		LocalAt  string `json:"local_at"`
		Bad      any    `json:"bad"`
	}
	var s rangeInput
	got := validateAs(t, reflect.TypeFor[rangeInput](), validation.For(&s,
		rule.Field(&s.EndsOn, rule.After(&s.StartsOn)),
		rule.Field(&s.EndsAt, rule.AfterOrEqual(&s.StartsOn)),
		rule.Field(&s.LocalAt, rule.After(&s.StartsAt)),
		rule.Field(&s.Bad, rule.Before(&s.StartsOn)),
	), map[string]any{
		"starts_on": "2026-03-01",
		"starts_at": "2026-03-01T09:00:00-05:00",
		"ends_on":   "2026-03-02",
		"ends_at":   "2026-03-02T00:00:00Z",
		"local_at":  "2026-03-01T14:30:00Z",
		"bad":       20260228.0,
	})
	want := map[string][]string{
		"ends_at": {"The ends at field must be a date after or equal to starts on."},
		"bad":     {"The bad field must be a date before starts on."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

func TestDecimalAndMultipleOfReadTheNumberExactly(t *testing.T) {
	type numInput struct {
		Exact    any `json:"exact"`
		Range    any `json:"range"`
		Tenths   any `json:"tenths"`
		Pairs    any `json:"pairs"`
		Tiny     any `json:"tiny"`
		Floating any `json:"floating"`
	}
	var s numInput
	got := validateAs(t, reflect.TypeFor[numInput](), validation.For(&s,
		rule.Field(&s.Exact, rule.Decimal(2)),
		rule.Field(&s.Range, rule.DecimalBetween(1, 3)),
		rule.Field(&s.Tenths, rule.MultipleOf(0.1)),
		rule.Field(&s.Pairs, rule.MultipleOf(2)),
		rule.Field(&s.Tiny, rule.MultipleOf(0.3)),
		rule.Field(&s.Floating, rule.MultipleOf(0.3)),
	), map[string]any{
		"exact":    "12.5",
		"range":    "12.5000",
		"tenths":   "0.3",
		"pairs":    "9007199254740993.00",
		"tiny":     "1e-100",
		"floating": 0.9,
	})
	want := map[string][]string{
		"exact": {"The exact field must have 2 decimal places."},
		"range": {"The range field must have 1-3 decimal places."},
		"pairs": {"The pairs field must be a multiple of 2."},
		"tiny":  {"The tiny field must be a multiple of 0.3."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type shipment struct {
	Shipping address   `json:"shipping"`
	Billing  *address  `json:"billing"`
	Lines    []line    `json:"lines"`
	Account  account   `json:"account"`
	Note     string    `json:"note"`
	Country  string    `json:"country"`
	Gifts    []*line   `json:"gifts"`
	Extra    *shipment `json:"extra"`
}

func (s *shipment) Rules() validation.Rules {
	return validation.For(s,
		rule.Field(&s.Note, rule.Required),
		rule.Field(&s.Shipping.Street, rule.Max(5)),
	)
}

type address struct {
	Street     string `json:"street"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
}

func (a *address) Rules() validation.Rules {
	return validation.For(a,
		rule.Field(&a.Street, rule.Required, rule.Alpha),
		rule.Field(&a.PostalCode, rule.When(a.Country == "US", rule.Required)).Label("ZIP code"),
	)
}

type line struct {
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
	Cost     float64 `json:"cost"`
}

func (l *line) Rules() validation.Rules {
	return validation.For(l,
		rule.Field(&l.Quantity, rule.Between(1, 99).Message("Order from :min to :max.")),
		rule.Field(&l.Price, rule.GT(&l.Cost)),
	)
}

type account struct {
	Password     string `json:"password"`
	Confirmation string `json:"password_confirmation"`
}

func (a *account) Rules() validation.Rules {
	return validation.For(a, rule.Field(&a.Password, rule.Confirmed.Message("The passwords don't match.")))
}

func TestNestedStructsCheckTheirFieldsWithTheirOwnRules(t *testing.T) {
	first := &shipment{
		Country:  "US",
		Shipping: address{Country: "CA", Street: "Long Street"},
		Lines:    []line{{Quantity: 0, Price: 5, Cost: 8}, {Quantity: 2, Price: 9, Cost: 3}},
		Account:  account{Password: "secret", Confirmation: "secret"},
		Gifts:    []*line{nil, {Quantity: 100}},
	}
	got := validateTarget(t, first, map[string]any{
		"country":  "US",
		"shipping": map[string]any{"country": "CA", "street": "Long Street"},
		"lines": []any{
			map[string]any{"quantity": 0.0, "price": 5.0, "cost": 8.0},
			map[string]any{"quantity": 2.0, "price": 9.0, "cost": 3.0},
		},
		"account": map[string]any{"password": "secret", "password_confirmation": "secret"},
		"gifts":   []any{nil, map[string]any{"quantity": 100.0}},
	})
	want := map[string][]string{
		"shipping.street":  {"The shipping.street field must not be greater than 5 characters.", "The shipping.street field must only contain letters."},
		"lines.0.quantity": {"Order from 1 to 99."},
		"lines.0.price":    {"The lines.0.price field must be greater than 8."},
		"note":             {"The note field is required."},
		"gifts.1.quantity": {"Order from 1 to 99."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}

	second := &shipment{
		Note:     "Leave at the door.",
		Shipping: address{Country: "US"},
		Billing:  &address{Street: "Main", Country: "US"},
		Account:  account{Password: "secret"},
	}
	got = validateTarget(t, second, map[string]any{
		"note":     "Leave at the door.",
		"shipping": map[string]any{"country": "US"},
		"billing":  map[string]any{"street": "Main", "country": "US"},
		"account":  map[string]any{"password": "secret"},
	})
	want = map[string][]string{
		"shipping.street":      {"The shipping.street field is required."},
		"shipping.postal_code": {"The ZIP code field is required."},
		"billing.postal_code":  {"The ZIP code field is required."},
		"account.password":     {"The passwords don't match."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type invoice struct {
	Currency string        `json:"currency"`
	Lines    []invoiceLine `json:"lines"`
}

func (i *invoice) Rules() validation.Rules {
	return validation.For(i, rule.Field(&i.Currency, rule.Required))
}

type invoiceLine struct {
	Currency string `json:"currency"`
}

func (l *invoiceLine) Rules() validation.Rules {
	return validation.For(l, rule.Field(&l.Currency, rule.Func(func(_ context.Context, f validation.Field) error {
		if f.Input()["currency"] != f.Value {
			return f.Fail("The :attribute must be " + f.Input()["currency"].(string) + ".")
		}
		return nil
	})))
}

func TestANestedStructsRuleMayReadTheWholeInput(t *testing.T) {
	target := &invoice{
		Currency: "USD",
		Lines:    []invoiceLine{{Currency: "USD"}, {Currency: "EUR"}},
	}
	got := validateTarget(t, target, map[string]any{
		"currency": "USD",
		"lines":    []any{map[string]any{"currency": "USD"}, map[string]any{"currency": "EUR"}},
	})
	want := map[string][]string{"lines.1.currency": {"The lines.1.currency must be USD."}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type menu struct {
	Items []menuItem `json:"items"`
}

func (m *menu) Rules() validation.Rules {
	return validation.For(m, rule.Field(&m.Items, rule.Required))
}

type menuItem struct {
	Title    string     `json:"title"`
	Children []menuItem `json:"children"`
}

func (m *menuItem) Rules() validation.Rules {
	return validation.For(m, rule.Field(&m.Title, rule.Required))
}

func TestANestedStructsRulesApplyAtEveryDepthOfATree(t *testing.T) {
	got := validateAs(t, reflect.TypeFor[menu](), validation.Rules{}, map[string]any{"items": []any{
		map[string]any{"title": "Docs", "children": []any{
			map[string]any{"children": []any{map[string]any{}}},
		}},
	}})
	want := map[string][]string{
		"items.0.children.0.title":            {"The items.0.children.0.title field is required."},
		"items.0.children.0.children.0.title": {"The items.0.children.0.children.0.title field is required."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type playlist struct {
	Tracks []track `json:"tracks"`
}

func (p *playlist) Rules() validation.Rules {
	return validation.For(p, rule.Field(&p.Tracks, rule.Required))
}

type track struct {
	Artists []string `json:"artists"`
}

func (tr *track) Rules() validation.Rules {
	return validation.For(tr, rule.Field(&tr.Artists, rule.Each(rule.Distinct)))
}

func TestDistinctInANestedStructsRulesComparesWithinTheStruct(t *testing.T) {
	target := &playlist{
		Tracks: []track{{Artists: []string{"Taylor"}}, {Artists: []string{"Taylor", "Jess", "Jess"}}},
	}
	got := validateTarget(t, target, map[string]any{"tracks": []any{
		map[string]any{"artists": []any{"Taylor"}},
		map[string]any{"artists": []any{"Taylor", "Jess", "Jess"}},
	}})
	want := map[string][]string{
		"tracks.1.artists.1": {"The tracks.1.artists.1 field has a duplicate value."},
		"tracks.1.artists.2": {"The tracks.1.artists.2 field has a duplicate value."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type stubFile struct {
	name        string
	size        int64
	contentType string
	extension   string
}

func (f stubFile) Name() string                 { return f.name }
func (f stubFile) Size() int64                  { return f.size }
func (f stubFile) ContentType() string          { return f.contentType }
func (f stubFile) Extension() string            { return f.extension }
func (f stubFile) Open() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }

func TestMimesAcceptsExtensionsAndMIMETypes(t *testing.T) {
	pdf := stubFile{name: "resume.pdf", size: 1024, contentType: "application/pdf", extension: "pdf"}
	jpg := stubFile{name: "photo.jpg", size: 1024, contentType: "image/jpeg", extension: "jpg"}
	mp4 := stubFile{name: "clip.mp4", size: 1024, contentType: "video/mp4", extension: "mp4"}
	png := stubFile{name: "logo.png", size: 1024, contentType: "image/png", extension: "png"}
	unknown := stubFile{name: "blob", size: 1024, contentType: "", extension: ""}

	type uploadForm struct {
		Attachment validation.File `json:"attachment"`
	}

	for _, test := range []struct {
		name  string
		types []string
		file  validation.File
		want  map[string][]string
	}{
		{
			name:  "matches extension in a mixed list",
			types: []string{"pdf", "video/*"},
			file:  pdf,
			want:  map[string][]string{},
		},
		{
			name:  "matches wildcard family in a mixed list",
			types: []string{"pdf", "video/*"},
			file:  mp4,
			want:  map[string][]string{},
		},
		{
			name:  "matches exact MIME type case-insensitively",
			types: []string{"APPLICATION/PDF"},
			file:  pdf,
			want:  map[string][]string{},
		},
		{
			name:  "matches wildcard family case-insensitively",
			types: []string{"VIDEO/*"},
			file:  mp4,
			want:  map[string][]string{},
		},
		{
			name:  "normalizes jpeg and leading dot",
			types: []string{".JPEG"},
			file:  jpg,
			want:  map[string][]string{},
		},
		{
			name:  "rejects non-matching file with mimes message",
			types: []string{"pdf", "video/*"},
			file:  png,
			want: map[string][]string{
				"attachment": {"The attachment field must be a file of type: pdf, video/*."},
			},
		},
		{
			name:  "rejects unknown file even when list has empty or bare wildcard entries",
			types: []string{"", ".", "/*"},
			file:  unknown,
			want: map[string][]string{
				"attachment": {"The attachment field must be a file of type: , ., /*."},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var f uploadForm
			failed, err := validation.Validator{
				Rules: validation.For(&f, rule.Field(&f.Attachment, rule.Mimes(test.types...))),
			}.Validate(t.Context(), validation.Input{
				Type:  reflect.TypeFor[uploadForm](),
				Files: map[jsontext.Pointer][]validation.File{"/attachment": {test.file}},
			})
			if err != nil {
				t.Fatal(err)
			}

			got := map[string][]string{}
			for field, messages := range failed.All() {
				got[field] = messages
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("errors differ (-want +got):\n%s", diff)
			}
		})
	}
}

type mapMember struct {
	Role                 string                       `json:"role"`
	InviteCode           string                       `json:"invite_code"`
	Password             string                       `json:"password"`
	PasswordConfirmation string                       `json:"password_confirmation"`
	Nickname             validation.Sometimes[string] `json:"nickname"`
}

func (m *mapMember) Rules() validation.Rules {
	return validation.For(m,
		rule.Field(&m.Role, rule.Required, rule.In("member", "admin").Message("Pick member or admin.")),
		rule.Field(&m.InviteCode, rule.When(m.Role == "admin", rule.Required)).Label("invite code"),
		rule.Field(&m.Password, rule.Confirmed),
		rule.Field(&m.Nickname, rule.Min(3)),
	)
}

type mapMembersForm struct {
	Users map[string]*mapMember `json:"users"`
}

type mapTracksForm struct {
	Tracks map[string]track `json:"tracks"`
}

func TestMapKeysWithDotsAsterisksAndEmptyStrings(t *testing.T) {
	t.Run("pointer struct, When, Confirmed, Sometimes, labels, and messages survive dots in map keys", func(t *testing.T) {
		target := &mapMembersForm{
			Users: map[string]*mapMember{
				"a": {Role: "member"},
				"a.b": {
					Role:                 "admin",
					Password:             "secret123",
					PasswordConfirmation: "different",
					Nickname:             validation.Sometimes[string]{Value: "ab", Present: true},
				},
				"c.d": {Role: "superadmin"},
				"":    {Role: "admin"},
			},
		}
		got := validateTarget(t, target, map[string]any{
			"users": map[string]any{
				"a": map[string]any{
					"role":        "member",
					"invite_code": "",
				},
				"a.b": map[string]any{
					"role":                  "admin",
					"invite_code":           "",
					"password":              "secret123",
					"password_confirmation": "different",
					"nickname":              "ab",
				},
				"c.d": map[string]any{
					"role": "superadmin",
				},
				"": map[string]any{
					"role":        "admin",
					"invite_code": "",
				},
			},
		})
		want := map[string][]string{
			"users..invite_code":    {"The invite code field is required."},
			"users.a.b.invite_code": {"The invite code field is required."},
			"users.a.b.password":    {"The users.a.b.password field confirmation does not match."},
			"users.a.b.nickname":    {"The users.a.b.nickname field must be at least 3 characters."},
			"users.c.d.role":        {"Pick member or admin."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("distinct in nested struct survives dots and literal asterisk map keys", func(t *testing.T) {
		target := &mapTracksForm{
			Tracks: map[string]track{
				"a.b":   {Artists: []string{"Taylor", "Taylor"}},
				"*":     {Artists: []string{"Jess"}},
				"other": {Artists: []string{"Jess"}},
			},
		}
		got := validateTarget(t, target, map[string]any{
			"tracks": map[string]any{
				"a.b":   map[string]any{"artists": []any{"Taylor", "Taylor"}},
				"*":     map[string]any{"artists": []any{"Jess"}},
				"other": map[string]any{"artists": []any{"Jess"}},
			},
		})
		want := map[string][]string{
			"tracks.a.b.artists.0": {"The tracks.a.b.artists.0 field has a duplicate value."},
			"tracks.a.b.artists.1": {"The tracks.a.b.artists.1 field has a duplicate value."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})
}

func TestLargeFailingWildcardListOrdersAndFormatsInLinearTime(t *testing.T) {
	const count = 5000
	items := make([]any, count)
	for i := range items {
		items[i] = float64(0)
	}

	type bulk struct {
		Tags []int `json:"tags"`
	}

	var b bulk
	failed, err := validation.Validator{
		Rules: validation.For(&b,
			rule.Field(&b.Tags, rule.Each(rule.Min(1).Message(":Attribute must be at least :min.")).Label("tag #:position")),
		),
	}.Validate(t.Context(), validation.Input{
		Type: reflect.TypeFor[bulk](),
		Data: map[string]any{"tags": items},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != count {
		t.Fatalf("got %d failed fields, want %d", len(failed), count)
	}
	if failed[0].Field != "tags.0" || failed[0].Messages[0] != "Tag #1 must be at least 1." {
		t.Fatalf("first error = %+v", failed[0])
	}
	if failed[count-1].Field != "tags.4999" || failed[count-1].Messages[0] != "Tag #5000 must be at least 1." {
		t.Fatalf("last error = %+v", failed[count-1])
	}
}

type badRulesReturnErr struct {
	Name string `json:"name"`
}

func (*badRulesReturnErr) Rules() (validation.Rules, error) { return validation.Rules{}, nil }

type badRulesParam struct {
	Name string `json:"name"`
}

func (*badRulesParam) Rules(_ int) validation.Rules { return validation.Rules{} }

type nestedBadRulesParent struct {
	Child *badRulesParam `json:"child"`
}

func TestAmbiguousJSONTagsAndUnsupportedRulesPanics(t *testing.T) {
	expectPanic := func(t *testing.T, want string, fn func()) {
		t.Helper()
		defer func() {
			value := recover()
			if value == nil || !strings.Contains(fmt.Sprint(value), want) {
				t.Errorf("recovered %v, want panic containing %q", value, want)
			}
		}()
		fn()
	}

	t.Run("unreferenced wildcard or dotted JSON tag on parent or nested struct panics", func(t *testing.T) {
		type starParent struct {
			Billing *address `json:"*"`
		}
		type dotParent struct {
			Billing address `json:"billing.contact"`
		}
		type nestedStar struct {
			Inner *starParent `json:"inner"`
		}

		// Type-only validation (Target == nil) must not turn json:"*" into a wildcard.
		expectPanic(t, `JSON name "*"`, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Type: reflect.TypeFor[starParent](),
				Data: map[string]any{"other": map[string]any{}},
			})
		})
		// Bound validation panics even when Billing is nil and parent has no Rules().
		expectPanic(t, `JSON name "*"`, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Target: &starParent{},
				Data:   map[string]any{},
			})
		})
		expectPanic(t, `JSON name "billing.contact"`, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Target: &dotParent{},
				Data:   map[string]any{},
			})
		})
		// Even a nil pointer to a nested struct with a bad JSON tag panics immediately.
		expectPanic(t, `JSON name "*"`, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Target: &nestedStar{},
				Data:   map[string]any{},
			})
		})
	})

	t.Run("unsupported Rules signatures panic on root and nested structs", func(t *testing.T) {
		expectPanic(t, "cannot be called here", func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Type: reflect.TypeFor[badRulesReturnErr](),
				Data: map[string]any{},
			})
		})
		expectPanic(t, "cannot be called here", func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Target: &nestedBadRulesParent{},
				Data:   map[string]any{},
			})
		})
	})
}

var embeddedRuleCalls int

type EmbeddedAddress struct {
	Street string `json:"street"`
	City   string `json:"city"`
}

func (a *EmbeddedAddress) Rules() validation.Rules {
	embeddedRuleCalls++
	return validation.For(a,
		rule.Field(&a.Street, rule.Required),
		rule.Field(&a.City, rule.Required, rule.Alpha),
	)
}

type EmbeddedContact struct {
	Email string `json:"email"`
}

func (c *EmbeddedContact) Rules() validation.Rules {
	return validation.For(c, rule.Field(&c.Email, rule.Required, rule.Email))
}

type EmbeddedLevel1 struct {
	EmbeddedAddress
	Region string `json:"region"`
}

func (l *EmbeddedLevel1) Rules() validation.Rules {
	return validation.For(l, rule.Field(&l.Region, rule.Required))
}

type customerWithOwnRules struct {
	Name string `json:"name"`
	EmbeddedAddress
}

func (c *customerWithOwnRules) Rules() validation.Rules {
	return validation.For(c, rule.Field(&c.Name, rule.Required))
}

type customerInheritingRules struct {
	Name string `json:"name"`
	EmbeddedAddress
}

type customerTwoEmbeds struct {
	EmbeddedAddress
	EmbeddedContact
}

type customerMultiLevel struct {
	EmbeddedLevel1
}

type customerShadowingCity struct {
	EmbeddedAddress
	City int `json:"city"`
}

func (c *customerShadowingCity) Rules() validation.Rules {
	return validation.For(c, rule.Field(&c.City, rule.Min(10)))
}

type customerPointerEmbed struct {
	Name string `json:"name"`
	*EmbeddedAddress
}

type wrapperPointerEmbed struct {
	Customer customerPointerEmbed `json:"customer"`
}

func TestEmbeddedStructRulesRunOnceAndRespectShadowing(t *testing.T) {
	t.Run("embedded Rules run alongside outer Rules", func(t *testing.T) {
		target := &customerWithOwnRules{}
		got := validateTarget(t, target, map[string]any{})
		want := map[string][]string{
			"name":   {"The name field is required."},
			"street": {"The street field is required."},
			"city":   {"The city field is required."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("promoted Rules from embedded struct run exactly once", func(t *testing.T) {
		embeddedRuleCalls = 0
		target := &customerInheritingRules{}
		got := validateTarget(t, target, map[string]any{})
		want := map[string][]string{
			"street": {"The street field is required."},
			"city":   {"The city field is required."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
		if embeddedRuleCalls != 1 {
			t.Errorf("EmbeddedAddress.Rules called %d times, want 1", embeddedRuleCalls)
		}

		// Type-only mode also invokes EmbeddedAddress.Rules exactly once.
		embeddedRuleCalls = 0
		got = validateAs(t, reflect.TypeFor[customerInheritingRules](), validation.Rules{}, map[string]any{})
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("type-only errors differ (-want +got):\n%s", diff)
		}
		if embeddedRuleCalls != 1 {
			t.Errorf("type-only EmbeddedAddress.Rules called %d times, want 1", embeddedRuleCalls)
		}
	})

	t.Run("two embedded structs both run their Rules", func(t *testing.T) {
		target := &customerTwoEmbeds{}
		got := validateTarget(t, target, map[string]any{"city": "123", "email": "not-an-email"})
		want := map[string][]string{
			"street": {"The street field is required."},
			"city":   {"The city field must only contain letters."},
			"email":  {"The email field must be a valid email address."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("multi-level embedding runs Rules at every level", func(t *testing.T) {
		target := &customerMultiLevel{}
		got := validateTarget(t, target, map[string]any{})
		want := map[string][]string{
			"street": {"The street field is required."},
			"city":   {"The city field is required."},
			"region": {"The region field is required."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("outer field shadowing embedded field skips embedded rules for shadowed field", func(t *testing.T) {
		target := &customerShadowingCity{City: 20}
		got := validateTarget(t, target, map[string]any{"street": "Main", "city": 20.0})
		if len(got) != 0 {
			t.Errorf("expected shadowed int city=20 to pass without embedded Alpha rule, got %v", got)
		}

		target2 := &customerShadowingCity{City: 5}
		got2 := validateTarget(t, target2, map[string]any{"city": 5.0})
		want2 := map[string][]string{
			"street": {"The street field is required."},
			"city":   {"The city field must be at least 10."},
		}
		if diff := cmp.Diff(want2, got2); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("embedded pointer struct runs concrete Rules at root and respects absent nested parent", func(t *testing.T) {
		// Nil concrete pointer embed at root runs its Rules (matching HTTP and type-only validation).
		want := map[string][]string{
			"street": {"The street field is required."},
			"city":   {"The city field is required."},
		}
		got := validateTarget(t, &customerPointerEmbed{Name: "Taylor"}, map[string]any{"name": "Taylor"})
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("root nil pointer embed errors differ (-want +got):\n%s", diff)
		}

		// Non-nil pointer embed runs its Rules.
		got = validateTarget(t, &customerPointerEmbed{Name: "Taylor", EmbeddedAddress: &EmbeddedAddress{}}, map[string]any{"name": "Taylor"})
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("non-nil pointer embed errors differ (-want +got):\n%s", diff)
		}

		// Nested nil pointer embed skips when parent object is absent or null and runs when present,
		// matching both bound Target and type-only modes.
		wantNested := map[string][]string{
			"customer.street": {"The customer.street field is required."},
			"customer.city":   {"The customer.city field is required."},
		}
		for _, mode := range []string{"target", "type"} {
			var gotAbsent, gotPresent map[string][]string
			if mode == "target" {
				gotAbsent = validateTarget(t, &wrapperPointerEmbed{}, map[string]any{})
				gotPresent = validateTarget(t, &wrapperPointerEmbed{}, map[string]any{"customer": map[string]any{}})
			} else {
				gotAbsent = validateAs(t, reflect.TypeFor[wrapperPointerEmbed](), validation.Rules{}, map[string]any{})
				gotPresent = validateAs(t, reflect.TypeFor[wrapperPointerEmbed](), validation.Rules{}, map[string]any{"customer": map[string]any{}})
			}
			if len(gotAbsent) != 0 {
				t.Errorf("%s: absent parent produced unexpected errors: %v", mode, gotAbsent)
			}
			if diff := cmp.Diff(wantNested, gotPresent); diff != "" {
				t.Errorf("%s: present parent errors differ (-want +got):\n%s", mode, diff)
			}
		}
	})
}

func TestExactNumericBoundsAvoidFloat64PrecisionLoss(t *testing.T) {
	type bigBounds struct {
		MaxInt     int64           `json:"max_int"`
		MinInt     int64           `json:"min_int"`
		BetweenInt int64           `json:"between_int"`
		SizeInt    int64           `json:"size_int"`
		MultInt    int64           `json:"mult_int"`
		MaxUint    uint64          `json:"max_uint"`
		MaxDec     numeric.Decimal `json:"max_dec"`
		MinDec     numeric.Decimal `json:"min_dec"`
	}

	var f bigBounds
	rules := validation.For(&f,
		rule.Field(&f.MaxInt, rule.Max(int64(9007199254740992))),
		rule.Field(&f.MinInt, rule.Min(int64(9007199254740993))),
		rule.Field(&f.BetweenInt, rule.Between(int64(9007199254740992), int64(9007199254740994))),
		rule.Field(&f.SizeInt, rule.Size(int64(9007199254740993))),
		rule.Field(&f.MultInt, rule.MultipleOf(int64(9007199254740993))),
		rule.Field(&f.MaxUint, rule.Max(uint64(math.MaxUint64-1))),
		rule.Field(&f.MaxDec, rule.Max(100)),
		rule.Field(&f.MinDec, rule.Min(100)),
	)

	failed, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Type: reflect.TypeFor[bigBounds](),
		Data: map[string]any{
			"max_int":     int64(9007199254740993),
			"min_int":     int64(9007199254740992),
			"between_int": int64(9007199254740995),
			"size_int":    int64(9007199254740992),
			"mult_int":    int64(9007199254740992),
			"max_uint":    float64(18446744073709551615),
			"max_dec":     "100.00000000000000001",
			"min_dec":     "99.99999999999999999",
		},
		NumberText: map[jsontext.Pointer]string{
			"/max_uint": "18446744073709551615",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for field, msgs := range failed.All() {
		got[field] = msgs
	}
	want := map[string][]string{
		"max_int":     {"The max int field must not be greater than 9007199254740992."},
		"min_int":     {"The min int field must be at least 9007199254740993."},
		"between_int": {"The between int field must be between 9007199254740992 and 9007199254740994."},
		"size_int":    {"The size int field must be 9007199254740993."},
		"mult_int":    {"The mult int field must be a multiple of 9007199254740993."},
		"max_uint":    {"The max uint field must not be greater than 18446744073709551614."},
		"max_dec":     {"The max dec field must not be greater than 100."},
		"min_dec":     {"The min dec field must be at least 100."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type coercedRulesForm struct {
	FromID int64           `json:"from_id"`
	ToID   int64           `json:"to_id"`
	FlagA  bool            `json:"flag_a"`
	FlagB  bool            `json:"flag_b"`
	Start  time.Time       `json:"start"`
	End    time.Time       `json:"end"`
	IDs    []int           `json:"ids"`
	Flags  []bool          `json:"flags"`
	Code   int             `json:"code"`
	Active bool            `json:"active"`
	IP     netip.Addr      `json:"ip"`
	Amount numeric.Decimal `json:"amount"`
}

func (f *coercedRulesForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.ToID, rule.Different(&f.FromID)),
		rule.Field(&f.FlagB, rule.Different(&f.FlagA)),
		rule.Field(&f.End, rule.Different(&f.Start)),
		rule.Field(&f.IDs, rule.DoesntContain(1), rule.Each(rule.Distinct)),
		rule.Field(&f.Flags, rule.DoesntContain(true), rule.Each(rule.Distinct)),
		rule.Field(&f.Code, rule.NotIn(1)),
		rule.Field(&f.Active, rule.NotIn(true)),
		rule.Field(&f.IP, rule.NotIn("2001:db8::1")),
		rule.Field(&f.Amount, rule.NotIn(10)),
	)
}

func TestCoercedBoundValuesMatchComparisonMembershipAndDistinctRules(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 13, 0, 0, 0, time.FixedZone("CET", 3600))
	t2 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	target := &coercedRulesForm{
		FromID: 42,
		ToID:   42,
		FlagA:  true,
		FlagB:  true,
		Start:  t1,
		End:    t2,
		IDs:    []int{1, 1, 1},
		Flags:  []bool{true, true, true},
		Code:   1,
		Active: true,
		IP:     netip.MustParseAddr("2001:0db8::1"),
		Amount: numeric.MustParse("10.00"),
	}
	got := validateTarget(t, target, map[string]any{
		"from_id": 42.0,
		"to_id":   "+42",
		"flag_a":  true,
		"flag_b":  "yes",
		"start":   "2026-01-01T13:00:00+01:00",
		"end":     "2026-01-01T12:00:00Z",
		"ids":     []any{"1", "01", "+1"},
		"flags":   []any{"yes", "on", "TRUE"},
		"code":    "01",
		"active":  "on",
		"ip":      "2001:0db8::1",
		"amount":  "10.00",
	})
	for _, field := range []string{
		"to_id", "flag_b", "end",
		"ids", "ids.0", "ids.1", "ids.2",
		"flags", "flags.0", "flags.1", "flags.2",
		"code", "active", "ip", "amount",
	} {
		if len(got[field]) == 0 {
			t.Errorf("expected %s to fail validation, got errors: %v", field, got)
		}
	}
}

func TestHardenedURLNumericExponentWhenMessageAndScalarMembership(t *testing.T) {
	t.Run("URL rejects empty-host and malformed-domain URLs", func(t *testing.T) {
		type form struct {
			Link string `json:"link"`
		}
		bad := []string{
			"http://:80",
			"http://:",
			"http://user@:",
			"https://user:pass@:443/path",
			"http://...",
			"http://foo..bar",
			"http://-example.com",
			"http://example-.com",
			"http://.",
		}
		for _, raw := range bad {
			f := &form{Link: raw}
			errs, err := validation.Validator{Rules: validation.For(f, rule.Field(&f.Link, rule.URL))}.Validate(t.Context(), validation.Input{
				Data:   map[string]any{"link": raw},
				Target: f,
			})
			if err != nil {
				t.Fatalf("%q: unexpected error: %v", raw, err)
			}
			if len(errs.Messages("link")) == 0 {
				t.Errorf("rule.URL accepted malformed URL %q", raw)
			}
		}
	})

	t.Run("Message wraps When rules and When panics outside validation.For", func(t *testing.T) {
		type form struct {
			Name string `json:"name"`
			Note string `json:"note"`
		}
		f := &form{}
		rules := validation.For(f,
			rule.Field(&f.Name, rule.Message(rule.When(true, rule.Required), "custom required")),
			rule.Field(&f.Note, rule.Message(rule.When(false, rule.Required), "should not run")),
		)
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: f,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := errs.Messages("name"); len(got) != 1 || got[0] != "custom required" {
			t.Fatalf("name errors = %v, want [custom required]", got)
		}
		if got := errs.Messages("note"); len(got) != 0 {
			t.Fatalf("note errors = %v, want none", got)
		}

		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected rule.When.Validate outside validation.For to panic")
			}
		}()
		_ = rule.When(true, rule.Required).Validate(t.Context(), validation.Field{Path: "name"})
	})

	t.Run("huge exponents and Go-only numeric syntax are bounded and rejected", func(t *testing.T) {
		type form struct {
			Items []float64 `json:"items"`
			Raw   string    `json:"raw"`
		}
		f := &form{}
		rules := validation.For(f,
			rule.Field(&f.Items, rule.Each(rule.Distinct, rule.Max(100))),
			rule.Field(&f.Raw, rule.Numeric),
		)
		// Type-only validation must finish quickly without OOM on "1e1000000000" or "1/2".
		for _, bad := range []string{"1e1000000000", "1/2", "1_000", "0x1p10"} {
			errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
				Data: map[string]any{
					"items": []any{bad, 1.0},
					"raw":   bad,
				},
				Type: reflect.TypeFor[form](),
			})
			if err != nil {
				t.Fatalf("%q: unexpected error: %v", bad, err)
			}
			if len(errs.Messages("raw")) == 0 {
				t.Errorf("rule.Numeric accepted %q", bad)
			}
		}
	})

	t.Run("NotIn and In parse decimal strings against bound int and float fields", func(t *testing.T) {
		type form struct {
			Rate  float64 `json:"rate"`
			Count int     `json:"count"`
			Ok    float64 `json:"ok"`
		}
		f := &form{Rate: 1.0, Count: 1, Ok: 1.0}
		rules := validation.For(f,
			rule.Field(&f.Rate, rule.NotIn("1.0")),
			rule.Field(&f.Count, rule.NotIn("1.0")),
			rule.Field(&f.Ok, rule.In("1.0")),
		)
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data:   map[string]any{"rate": 1.0, "count": 1.0, "ok": 1.0},
			Target: f,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("rate")) == 0 || len(errs.Messages("count")) == 0 {
			t.Fatalf("expected rate and count to fail NotIn(\"1.0\"), got %v", errs)
		}
		if len(errs.Messages("ok")) != 0 {
			t.Fatalf("expected ok to pass In(\"1.0\"), got %v", errs)
		}
	})

	t.Run("Message wraps Each and When(Each) while keeping labels", func(t *testing.T) {
		type form struct {
			Tags  []string `json:"tags"`
			Codes []string `json:"codes"`
		}
		f := &form{}
		rules := validation.For(f,
			rule.Field(&f.Tags, rule.Message(rule.Each(rule.Required).Label("tag"), "Provide :attribute.")),
			rule.Field(&f.Codes, rule.Message(rule.When(true, rule.Each(rule.Min(3))), "Each code needs 3 chars.")),
		)
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data: map[string]any{
				"tags":  []any{""},
				"codes": []any{"ab"},
			},
			Target: f,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := errs.Messages("tags.0"); len(got) != 1 || got[0] != "Provide tag." {
			t.Fatalf("tags.0 errors = %v, want [Provide tag.]", got)
		}
		if got := errs.Messages("codes.0"); len(got) != 1 || got[0] != "Each code needs 3 chars." {
			t.Fatalf("codes.0 errors = %v, want [Each code needs 3 chars.]", got)
		}
	})

	t.Run("Integer rejects malformed multi-sign strings on signed and unsigned fields", func(t *testing.T) {
		type form struct {
			Unsigned uint64 `json:"unsigned"`
			Signed   int64  `json:"signed"`
		}
		f := &form{}
		rules := validation.For(f,
			rule.Field(&f.Unsigned, rule.Integer),
			rule.Field(&f.Signed, rule.Integer),
		)
		for _, bad := range []string{"-------0", "-+-+0", "++0", "--0", "--1", "+-1"} {
			errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
				Data: map[string]any{"unsigned": bad, "signed": bad},
				Type: reflect.TypeFor[form](),
			})
			if err != nil {
				t.Fatalf("%q: unexpected error: %v", bad, err)
			}
			if len(errs.Messages("unsigned")) == 0 {
				t.Errorf("rule.Integer accepted %q for unsigned field", bad)
			}
			if len(errs.Messages("signed")) == 0 {
				t.Errorf("rule.Integer accepted %q for signed field", bad)
			}
		}
		for _, okVal := range []string{"0", "-0", "+0", "42", "+42"} {
			errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
				Data: map[string]any{"unsigned": okVal, "signed": okVal},
				Type: reflect.TypeFor[form](),
			})
			if err != nil || len(errs) != 0 {
				t.Errorf("rule.Integer rejected valid %q: errs=%v err=%v", okVal, errs, err)
			}
		}
	})

	t.Run("huge mantissas are rejected quickly and cannot round-bypass Min or Max", func(t *testing.T) {
		type form struct {
			Amount numeric.Decimal `json:"amount"`
			Price  numeric.Decimal `json:"price"`
			Limit  numeric.Decimal `json:"limit"`
		}
		f := &form{
			Price: numeric.MustParse("10.00"),
			Limit: numeric.MustParse("10.000"),
		}
		rules := validation.For(f,
			rule.Field(&f.Amount, rule.Min(1), rule.MultipleOf(1)),
			rule.Field(&f.Price, rule.GTE(&f.Limit), rule.LTE(&f.Limit)),
		)

		start := time.Now()
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data: map[string]any{
				"amount": "0." + strings.Repeat("9", 1500),
				"price":  "10.00",
				"limit":  "10.000",
			},
			Type: reflect.TypeFor[form](),
		})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("validation took %v on huge mantissa", elapsed)
		}
		if len(errs.Messages("amount")) != 2 {
			t.Fatalf("expected amount to fail both Min(1) and MultipleOf(1), got %v", errs)
		}
		if len(errs.Messages("price")) != 0 {
			t.Fatalf("expected equal numeric.Decimal comparison to pass, got %v", errs)
		}

		// Also verify bound numeric.Decimal direct comparison in compared().
		errs, err = validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data: map[string]any{
				"price": "10.00",
				"limit": "10.000",
			},
			Target: f,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs) != 0 {
			t.Fatalf("expected bound numeric.Decimal comparison to pass, got %v", errs)
		}
	})

	t.Run("Validator panics on non-struct root types containing Sometimes", func(t *testing.T) {
		assertPanics := func(t *testing.T, fn func()) {
			t.Helper()
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected panic, got none")
				}
				if !strings.Contains(fmt.Sprint(r), "can only be used as a direct struct field") {
					t.Fatalf("unexpected panic: %v", r)
				}
			}()
			fn()
		}

		assertPanics(t, func() {
			_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
				Data: map[string]any{},
				Type: reflect.TypeFor[[]validation.Sometimes[int]](),
			})
		})
		assertPanics(t, func() {
			var s []validation.Sometimes[int]
			_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
				Data:   map[string]any{},
				Target: &s,
			})
		})
	})
}

type directTargetItem struct {
	Name string `json:"name"`
	Code int    `json:"code"`
}

func (i *directTargetItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.Name, rule.Required),
		rule.Field(&i.Code, rule.In(1, 2)),
	)
}

func TestValidatorTargetNonStructAndPointerUnwrap(t *testing.T) {
	t.Run("pointer to pointer struct target runs Rules and supports Bound", func(t *testing.T) {
		item := &directTargetItem{Name: "", Code: 1}
		errs, err := (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{"name": "", "code": "01"},
			Target: &item,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("name")) == 0 || len(errs.Messages("code")) != 0 {
			t.Fatalf("got errors %v, want only name required (code=1 bound)", errs)
		}

		// Nil inner pointer still runs struct Rules.
		var nilItem *directTargetItem
		errs, err = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{"name": ""},
			Target: &nilItem,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("name")) == 0 {
			t.Fatalf("expected nil *struct target to still run Rules, got %v", errs)
		}
	})

	t.Run("slice, array, and map targets run nested struct Rules and support Bound", func(t *testing.T) {
		sliceTarget := []directTargetItem{{Name: "", Code: 1}}
		errs, err := (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{"0": map[string]any{"name": "", "code": "01"}},
			Target: &sliceTarget,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("0.name")) == 0 || len(errs.Messages("0.code")) != 0 {
			t.Fatalf("slice target got %v, want only 0.name", errs)
		}

		arrayTarget := [2]directTargetItem{{Name: "ok", Code: 2}, {Name: "", Code: 9}}
		errs, err = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data: map[string]any{
				"0": map[string]any{"name": "ok", "code": 2},
				"1": map[string]any{"name": "", "code": 9},
			},
			Target: &arrayTarget,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("1.name")) == 0 || len(errs.Messages("1.code")) == 0 || len(errs.Messages("0.name")) != 0 {
			t.Fatalf("array target got %v, want 1.name and 1.code", errs)
		}

		mapTarget := map[string]directTargetItem{"first": {Name: "", Code: 1}}
		errs, err = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{"first": map[string]any{"name": "", "code": "01"}},
			Target: &mapTarget,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("first.name")) == 0 || len(errs.Messages("first.code")) != 0 {
			t.Fatalf("map target got %v, want only first.name", errs)
		}
	})
}

type lowerText string

func (l *lowerText) UnmarshalText(b []byte) error {
	*l = lowerText(strings.ToLower(strings.TrimSpace(string(b))))
	return nil
}

type opaqueLowerToken struct {
	raw string
}

func (o *opaqueLowerToken) UnmarshalText(b []byte) error {
	o.raw = strings.ToLower(strings.TrimSpace(string(b)))
	return nil
}

func TestTypeOnlyTextUnmarshalerComparisons(t *testing.T) {
	type form struct {
		IP              netip.Addr       `json:"ip"`
		IPOther         netip.Addr       `json:"ip_other"`
		IPConfirmation  netip.Addr       `json:"ip_confirmation"`
		IPs             []netip.Addr     `json:"ips"`
		Tag             lowerText        `json:"tag"`
		TagOther        lowerText        `json:"tag_other"`
		TagConfirmation lowerText        `json:"tag_confirmation"`
		Tags            []lowerText      `json:"tags"`
		Tok             opaqueLowerToken `json:"tok"`
		TokOther        opaqueLowerToken `json:"tok_other"`
		TokConfirmation opaqueLowerToken `json:"tok_confirmation"`
	}

	var f form
	rules := validation.For(&f,
		rule.Field(&f.IP, rule.Same(&f.IPOther), rule.Confirmed, rule.In("2001:db8::1"), rule.NotIn("2001:db8::1")),
		rule.Field(&f.IPOther, rule.Different(&f.IP)),
		rule.Field(&f.IPs, rule.Contains("2001:db8::1"), rule.DoesntContain("2001:db8::1")),
		rule.Field(&f.Tag, rule.Same(&f.TagOther), rule.Confirmed, rule.In("admin"), rule.NotIn("admin")),
		rule.Field(&f.TagOther, rule.Different(&f.Tag)),
		rule.Field(&f.Tags, rule.Contains("admin"), rule.DoesntContain("admin")),
		rule.Field(&f.Tok, rule.Same(&f.TokOther), rule.Confirmed),
		rule.Field(&f.TokOther, rule.Different(&f.Tok)),
	)

	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{
			"ip":               "2001:0db8::0001",
			"ip_other":         "2001:db8:0:0::1",
			"ip_confirmation":  "2001:0db8:0000:0000:0000:0000:0000:0001",
			"ips":              []any{"2001:0db8::0001"},
			"tag":              "  ADMIN ",
			"tag_other":        "admin",
			"tag_confirmation": "Admin",
			"tags":             []any{"ADMIN"},
			"tok":              "SECRET",
			"tok_other":        "secret",
			"tok_confirmation": " Secret ",
		},
		Type: reflect.TypeFor[form](),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Same, Confirmed, In, and Contains must all PASS; NotIn, Different, and DoesntContain must FAIL.
	for _, tc := range []struct {
		field string
		want  []string
	}{
		{"ip", []string{"The selected ip is invalid."}},
		{"ip_other", []string{"The ip other field and ip must be different."}},
		{"ips", []string{"The ips field must not contain any of the following: 2001:db8::1."}},
		{"tag", []string{"The selected tag is invalid."}},
		{"tag_other", []string{"The tag other field and tag must be different."}},
		{"tags", []string{"The tags field must not contain any of the following: admin."}},
		{"tok_other", []string{"The tok other field and tok must be different."}},
	} {
		if diff := cmp.Diff(tc.want, errs.Messages(tc.field)); diff != "" {
			t.Errorf("field %q errors differ (-want +got):\n%s", tc.field, diff)
		}
	}
	if got := errs.Messages("tok"); len(got) != 0 {
		t.Errorf("expected tok Same+Confirmed to pass, got %v", got)
	}
}

func TestUnexportedFieldsWithCanonicalTypesAndNestedUnexportedMap(t *testing.T) {
	type record struct {
		meta  string
		extra map[string]int
		Price numeric.Decimal `json:"price"`
		At    time.Time       `json:"at"`
		ID    *int            `json:"id"`
	}
	type form struct {
		Items []record `json:"items"`
		A     record   `json:"a"`
		B     record   `json:"b"`
	}

	id1, id2 := 7, 7
	p1, _ := numeric.Parse("10.00")
	p2, _ := numeric.Parse("10")
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := t1.In(time.FixedZone("UTC+2", 2*3600))

	// Same unexported fields + canonical equal exported fields -> duplicate / equal.
	sameTarget := form{
		Items: []record{
			{meta: "x", extra: map[string]int{"k": 1}, Price: p1, At: t1, ID: &id1},
			{meta: "x", extra: map[string]int{"k": 1}, Price: p2, At: t2, ID: &id2},
		},
		A: record{meta: "x", extra: map[string]int{"k": 1}, Price: p1, At: t1, ID: &id1},
		B: record{meta: "x", extra: map[string]int{"k": 1}, Price: p2, At: t2, ID: &id2},
	}
	rules := validation.For(&sameTarget,
		rule.Field(&sameTarget.Items, rule.Each(rule.Distinct)),
		rule.Field(&sameTarget.A, rule.Different(&sameTarget.B)),
	)
	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{
			"items": []any{
				map[string]any{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
				map[string]any{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
			},
			"a": map[string]any{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
			"b": map[string]any{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
		},
		Target: &sameTarget,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs.Messages("items.0")) == 0 || len(errs.Messages("items.1")) == 0 || len(errs.Messages("a")) == 0 {
		t.Fatalf("expected items.0, items.1, and a to fail, got %v", errs)
	}

	// Different unexported fields -> distinct / different even when exported fields match!
	diffTarget := form{
		Items: []record{
			{meta: "x", extra: map[string]int{"k": 1}, Price: p1, At: t1, ID: &id1},
			{meta: "y", extra: map[string]int{"k": 1}, Price: p2, At: t2, ID: &id2},
		},
		A: record{meta: "x", extra: map[string]int{"k": 1}, Price: p1, At: t1, ID: &id1},
		B: record{meta: "y", extra: map[string]int{"k": 1}, Price: p2, At: t2, ID: &id2},
	}
	errs, err = validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{
			"items": []any{
				map[string]any{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
				map[string]any{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
			},
			"a": map[string]any{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
			"b": map[string]any{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
		},
		Target: &diffTarget,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 {
		t.Fatalf("expected distinct unexported fields to pass, got %v", errs)
	}
}

func TestFixedArrayFieldItemsExpandsUnsubmittedSlots(t *testing.T) {
	type form struct {
		Codes [3]int  `json:"codes"`
		Ptrs  [3]*int `json:"ptrs"`
	}
	var f form
	rules := validation.For(&f,
		rule.Field(&f.Codes, rule.In(1, 2), rule.RequiredKeys("0", "1")),
		rule.Field(&f.Ptrs, rule.In(1, 2)),
	)

	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{
			"codes": []any{1},
			"ptrs":  []any{1},
		},
		Type: reflect.TypeFor[form](),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := errs.Messages("codes"); len(got) != 2 {
		t.Fatalf("expected codes to fail both In and RequiredKeys, got %v", got)
	}
	if got := errs.Messages("ptrs"); len(got) != 1 {
		t.Fatalf("expected ptrs to fail In on unsubmitted slots, got %v", got)
	}
}

// --- Regression tests for Round 4 red-team hardening ---

type ptrRole int

const (
	ptrRoleGuest ptrRole = iota
	ptrRoleAdmin
	ptrRoleMember
	ptrRoleInvalid
)

func (r *ptrRole) MarshalText() ([]byte, error) {
	switch *r {
	case ptrRoleGuest:
		return []byte("guest"), nil
	case ptrRoleAdmin:
		return []byte("admin"), nil
	case ptrRoleMember:
		return []byte("member"), nil
	default:
		return nil, errors.New("unknown role")
	}
}

func (r *ptrRole) UnmarshalText(text []byte) error {
	switch string(text) {
	case "guest":
		*r = ptrRoleGuest
	case "admin":
		*r = ptrRoleAdmin
	case "member":
		*r = ptrRoleMember
	default:
		return errors.New("unknown role")
	}

	return nil
}

func TestPointerReceiverTextMarshalerInNotInContainsDoesntContain(t *testing.T) {
	type form struct {
		Role  ptrRole   `json:"role"`
		Other ptrRole   `json:"other"`
		Roles []ptrRole `json:"roles"`
	}

	var f form
	notInRules := validation.For(&f,
		rule.Field(&f.Role, rule.NotIn(ptrRoleAdmin)),
		rule.Field(&f.Roles, rule.DoesntContain(ptrRoleAdmin)),
	)
	inRules := validation.For(&f,
		rule.Field(&f.Role, rule.In(ptrRoleGuest, ptrRoleMember)),
		rule.Field(&f.Roles, rule.Contains(ptrRoleAdmin).Message("Must include :values.")),
	)

	// Bound Target: "admin" must fail NotIn(ptrRoleAdmin) and DoesntContain(ptrRoleAdmin),
	// and fail In(ptrRoleGuest, ptrRoleMember), while passing Contains(ptrRoleAdmin).
	boundAdmin := form{Role: ptrRoleAdmin, Roles: []ptrRole{ptrRoleGuest, ptrRoleAdmin}}
	errs, err := validation.Validator{Rules: notInRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"role": "admin", "roles": []any{"guest", "admin"}},
		Target: &boundAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs.Messages("role")) == 0 {
		t.Fatalf("expected role=admin to fail NotIn(ptrRoleAdmin), got %v", errs)
	}
	if got := errs.Messages("roles"); len(got) == 0 || !strings.Contains(got[0], "admin") {
		t.Fatalf("expected roles to fail DoesntContain with 'admin' in message, got %v", got)
	}

	// Bound Target: safe role passes NotIn and DoesntContain, and passes In while failing Contains(ptrRoleAdmin).
	boundMember := form{Role: ptrRoleMember, Roles: []ptrRole{ptrRoleGuest}}
	errs, err = validation.Validator{Rules: notInRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"role": "member", "roles": []any{"guest"}},
		Target: &boundMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 {
		t.Fatalf("expected member/guest to pass NotIn and DoesntContain, got %v", errs)
	}

	errs, err = validation.Validator{Rules: inRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"role": "member", "roles": []any{"guest"}},
		Target: &boundMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs.Messages("role")) != 0 {
		t.Fatalf("expected role=member to pass In(guest, member), got %v", errs)
	}
	if got := errs.Messages("roles"); len(got) == 0 || !strings.Contains(got[0], "admin") {
		t.Fatalf("expected roles=[guest] to fail Contains(ptrRoleAdmin) mentioning 'admin', got %v", got)
	}

	// Unbound type-only mode must enforce the exact same checks.
	errs, err = validation.Validator{Rules: notInRules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"role": "admin", "roles": []any{"admin"}},
		Type: reflect.TypeFor[form](),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs.Messages("role")) == 0 || len(errs.Messages("roles")) == 0 {
		t.Fatalf("expected unbound admin to fail NotIn and DoesntContain, got %v", errs)
	}

	// MarshalText returning an error must never fall back to matching its raw integer value ("3").
	errRules := validation.For(&f, rule.Field(&f.Role, rule.In(ptrRoleInvalid)))
	errs, err = validation.Validator{Rules: errRules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"role": "3"},
		Type: reflect.TypeFor[form](),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(errs.Messages("role")) == 0 {
		t.Fatalf("expected unmarshalable target to match nothing (not raw int '3'), got %v", errs)
	}

	// Same / Different on pointer-receiver TextMarshaler compares via MarshalText, not raw int.
	sameRules := validation.For(&f, rule.Field(&f.Role, rule.Same(&f.Other)))
	sameTarget := form{Role: ptrRoleAdmin, Other: ptrRoleAdmin}
	errs, err = validation.Validator{Rules: sameRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"role": "admin", "other": "admin"},
		Target: &sameTarget,
	})
	if err != nil || len(errs) != 0 {
		t.Fatalf("expected matching pointer-receiver roles to pass Same, got errs=%v err=%v", errs, err)
	}
}

type unexportedRulesEmbed struct {
	Secret string `json:"secret"`
}

func (u *unexportedRulesEmbed) Rules() validation.Rules {
	return validation.For(u, rule.Field(&u.Secret, rule.Required))
}

type formWithUnexportedRulesEmbed struct {
	unexportedRulesEmbed
	Title string `json:"title"`
}

type formWithUnexportedPtrRulesEmbed struct {
	*unexportedRulesEmbed
	Title string `json:"title"`
}

type formWithJSONIgnoredRulesEmbed struct {
	EmbeddedAddress `json:"-"`
	Title           string `json:"title"`
}

type formWithJSONIgnoredPtrRulesEmbed struct {
	*EmbeddedAddress `json:"-"`
	Title            string `json:"title"`
}

type unexportedRulesInterface interface {
	Rules() validation.Rules
}

type formWithUnexportedRulesInterface struct {
	unexportedRulesInterface
	Title string `json:"title"`
}

type ExportedRulesInterface interface {
	Rules() validation.Rules
}

type BadRulesInterface interface {
	Rules() int
}

type formWithBadRulesInterface struct {
	BadRulesInterface
	Title string `json:"title"`
}

type formWithExportedRulesInterface struct {
	ExportedRulesInterface `json:"-"`
	Title                  string `json:"title"`
}

type WrapperWithRulesInterface struct {
	ExportedRulesInterface `json:"-"`
}

type formWithWrappedRulesInterface struct {
	WrapperWithRulesInterface
	Title string `json:"title"`
	Code  string `json:"code"`
}

func (f *formWithWrappedRulesInterface) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Code, rule.Required))
}

type titleRequiredProvider struct {
	Title string `json:"title"`
}

func (p *titleRequiredProvider) Rules() validation.Rules {
	return validation.For(p, rule.Field(&p.Title, rule.Required))
}

func assertValidationPanics(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		got := recover()
		if got == nil || !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("recovered %v, want panic containing %q", got, want)
		}
	}()
	fn()
}

func TestEmbeddedRulesUnexportedJSONIgnoredAndInterfaceNeverSilentlySkipped(t *testing.T) {
	assertValidationPanics(t, "unexported embedded struct", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithUnexportedRulesEmbed{},
		})
	})
	assertValidationPanics(t, "unexported embedded struct", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithUnexportedPtrRulesEmbed{},
		})
	})
	assertValidationPanics(t, `json:"-"`, func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithJSONIgnoredRulesEmbed{},
		})
	})
	assertValidationPanics(t, `json:"-"`, func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithJSONIgnoredPtrRulesEmbed{},
		})
	})
	assertValidationPanics(t, "unexported embedded interface", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithUnexportedRulesInterface{},
		})
	})
	assertValidationPanics(t, "returns int", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithBadRulesInterface{},
		})
	})
	assertValidationPanics(t, "nil interface", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data:   map[string]any{},
			Target: &formWithExportedRulesInterface{},
		})
	})
	assertValidationPanics(t, "without a bound Target", func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Data: map[string]any{},
			Type: reflect.TypeFor[formWithExportedRulesInterface](),
		})
	})

	// Non-nil exported embedded interface invokes Rules at root.
	got := validateTarget(t, &formWithExportedRulesInterface{
		ExportedRulesInterface: &titleRequiredProvider{},
	}, map[string]any{})
	if diff := cmp.Diff(map[string][]string{"title": {"The title field is required."}}, got); diff != "" {
		t.Errorf("root interface embed errors differ (-want +got):\n%s", diff)
	}

	// Non-nil exported embedded interface inside an exported embedded struct wrapper
	// runs alongside the outer struct's own Rules.
	got = validateTarget(t, &formWithWrappedRulesInterface{
		WrapperWithRulesInterface: WrapperWithRulesInterface{
			ExportedRulesInterface: &titleRequiredProvider{},
		},
	}, map[string]any{})
	want := map[string][]string{
		"code":  {"The code field is required."},
		"title": {"The title field is required."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("wrapped interface embed errors differ (-want +got):\n%s", diff)
	}
}

func TestNaNAndInfRejectedInDirectValidatorCalls(t *testing.T) {
	type form struct {
		A any `json:"a"`
		B any `json:"b"`
	}
	var f form
	rules := validation.For(&f,
		rule.Field(&f.A, rule.Numeric, rule.Min(0), rule.Max(100)),
		rule.Field(&f.B, rule.GT(&f.A)),
	)

	nonFinite := []any{
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float32(math.NaN()),
		float32(math.Inf(1)),
		float32(math.Inf(-1)),
	}
	for _, bad := range nonFinite {
		field := validation.Field{Path: "a", Value: bad, Present: true}
		if _, ok := field.Number(); ok {
			t.Errorf("Field{Value: %T(%v)}.Number() succeeded, want false", bad, bad)
		}

		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Data: map[string]any{"a": bad, "b": 10.0},
			Type: reflect.TypeFor[form](),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(errs.Messages("a")) != 3 {
			t.Errorf("value %T(%v): expected Numeric, Min, and Max to fail on a, got %v", bad, bad, errs.Messages("a"))
		}
		if len(errs.Messages("b")) == 0 {
			t.Errorf("value %T(%v): expected GT to fail when compared against non-finite a, got %v", bad, bad, errs)
		}
	}
}

func TestLargeNumericDecimalExceedingFloat64Range(t *testing.T) {
	type form struct {
		Amount numeric.Decimal `json:"amount"`
		Limit  numeric.Decimal `json:"limit"`
		Cap    float64         `json:"cap"`
	}
	var f form

	// Bound Target tests with 1e400 and 1e500 (> math.MaxFloat64 ~1.8e308).
	d400 := numeric.MustParse("1e400")
	d500 := numeric.MustParse("1e500")
	neg400 := numeric.MustParse("-1e400")

	passRules := validation.For(&f,
		rule.Field(&f.Amount, rule.Numeric, rule.Min(0), rule.LT(&f.Limit), rule.LTE(&f.Limit), rule.GT(&f.Cap), rule.MultipleOf(10)),
		rule.Field(&f.Limit, rule.GT(&f.Amount), rule.GTE(&f.Amount)),
	)
	target := form{Amount: d400, Limit: d500, Cap: 100}
	errs, err := validation.Validator{Rules: passRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"amount": "1e400", "limit": "1e500", "cap": 100.0},
		Target: &target,
	})
	if err != nil || len(errs) != 0 {
		t.Fatalf("expected 1e400 < 1e500 and > 100 to pass, got errs=%v err=%v", errs, err)
	}

	// Failing bounds: Max(100), Between(0, 100), Size(100), GT(limit), GTE(limit) must all fail on 1e400 < 1e500.
	failRules := validation.For(&f,
		rule.Field(&f.Amount, rule.Max(100), rule.Between(0, 100), rule.Size(100), rule.GT(&f.Limit), rule.GTE(&f.Limit)),
	)
	errs, err = validation.Validator{Rules: failRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"amount": "1e400", "limit": "1e500"},
		Target: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := errs.Messages("amount"); len(got) != 5 {
		t.Fatalf("expected all 5 failing rules on 1e400, got %v", got)
	}
	if !strings.Contains(errs.Messages("amount")[3], "1e500") {
		t.Errorf("expected GT failure message to include '1e500', got %q", errs.Messages("amount")[3])
	}

	// Negative huge decimal: Max(0) passes, Min(0) fails.
	negTarget := form{Amount: neg400, Limit: d400}
	negRules := validation.For(&f,
		rule.Field(&f.Amount, rule.Max(0), rule.LT(&f.Limit)),
	)
	errs, err = validation.Validator{Rules: negRules}.Validate(t.Context(), validation.Input{
		Data:   map[string]any{"amount": "-1e400", "limit": "1e400"},
		Target: &negTarget,
	})
	if err != nil || len(errs) != 0 {
		t.Fatalf("expected -1e400 <= 0 and < 1e400 to pass, got errs=%v err=%v", errs, err)
	}

	// Unbound type-only validation also handles numeric.Decimal > 1.8e308.
	errs, err = validation.Validator{Rules: passRules}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"amount": "1e400", "limit": "1e500", "cap": 100.0},
		Type: reflect.TypeFor[form](),
	})
	if err != nil || len(errs) != 0 {
		t.Fatalf("expected unbound 1e400 < 1e500 to pass, got errs=%v err=%v", errs, err)
	}
}

// --- Regression tests for Round 5 red-team hardening ---

type Round5RulesInner struct {
	Code string `json:"code"`
}

func (r *Round5RulesInner) Rules() validation.Rules {
	return validation.For(r, rule.Field(&r.Code, rule.Required))
}

type Round5DupEmbedA struct {
	Inner Round5RulesInner `json:"Other"`
}

type Round5DupEmbedB struct {
	Other string
}

func TestDuplicateJSONTagsPanicInValidator(t *testing.T) {
	expectPanic := func(t *testing.T, want string, fn func()) {
		t.Helper()
		defer func() {
			value := recover()
			if value == nil || !strings.Contains(fmt.Sprint(value), want) {
				t.Errorf("recovered %v, want panic containing %q", value, want)
			}
		}()
		fn()
	}

	type dupEmbeddedRules struct {
		Round5RulesInner `json:"Item"`
		Item             string
	}
	type dupNamedRules struct {
		Inner Round5RulesInner `json:"Other"`
		Other string
	}
	type dupSiblingEmbeds struct {
		Round5DupEmbedA
		Round5DupEmbedB
	}
	explicitDupTags := reflect.StructOf([]reflect.StructField{
		{Name: "Inner", Type: reflect.TypeFor[Round5RulesInner](), Tag: `json:"item"`},
		{Name: "Other", Type: reflect.TypeFor[string](), Tag: `json:"item"`},
	})

	for _, tc := range []struct {
		typ reflect.Type
		dup string
	}{
		{reflect.TypeFor[dupEmbeddedRules](), "Item"},
		{reflect.TypeFor[dupNamedRules](), "Other"},
		{reflect.TypeFor[dupSiblingEmbeds](), "Other"},
		{explicitDupTags, "item"},
	} {
		want := fmt.Sprintf("multiple fields with JSON name %q", tc.dup)
		expectPanic(t, want, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Type: tc.typ,
				Data: map[string]any{},
			})
		})
		expectPanic(t, want, func() {
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
				Target: reflect.New(tc.typ).Interface(),
				Data:   map[string]any{},
			})
		})
	}
}

type round5PolicyRules interface {
	Rules() validation.Rules
}

type round5WithIgnoredPolicy struct {
	round5PolicyRules `json:"-"`
}

type PolicyRules interface {
	Rules() validation.Rules
}

type Round5WithIgnoredPolicy struct {
	PolicyRules `json:"-"`
}

type round5PolicyImpl struct {
	Code string `json:"code"`
}

func (p *round5PolicyImpl) Rules() validation.Rules {
	return validation.For(p, rule.Field(&p.Code, rule.Required))
}

type round5FormWithPtrToIgnoredPolicy struct {
	*Round5WithIgnoredPolicy
	Name string `json:"name"`
}

type Round5NestedInPtrBase struct {
	Inner Round5RulesInner `json:"inner"`
}

type round5FormWithNestedInPtrBase struct {
	*Round5NestedInPtrBase
	Name string `json:"name"`
}

func TestNilEmbeddedPointerStructRulesAndInterfaces(t *testing.T) {
	expectPanic := func(t *testing.T, want string, fn func()) {
		t.Helper()
		defer func() {
			value := recover()
			if value == nil || !strings.Contains(fmt.Sprint(value), want) {
				t.Errorf("recovered %v, want panic containing %q", value, want)
			}
		}()
		fn()
	}

	// Nil embedded pointer struct wrapping a json:"-" Rules interface must panic instead of silently skipping.
	expectPanic(t, "nil pointer", func() {
		_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
			Target: &round5FormWithPtrToIgnoredPolicy{Name: "Taylor"},
			Data:   map[string]any{"name": "Taylor"},
		})
	})
	expectPanic(t, "cannot run without a bound Target", func() {
		_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
			Type: reflect.TypeFor[round5FormWithPtrToIgnoredPolicy](),
			Data: map[string]any{"name": "Taylor"},
		})
	})

	// Initialized embedded pointer struct with non-nil Rules interface runs its Rules.
	got := validateTarget(t, &round5FormWithPtrToIgnoredPolicy{
		Round5WithIgnoredPolicy: &Round5WithIgnoredPolicy{PolicyRules: &round5PolicyImpl{}},
		Name:                    "Taylor",
	}, map[string]any{"name": "Taylor"})
	if diff := cmp.Diff(map[string][]string{"code": {"The code field is required."}}, got); diff != "" {
		t.Errorf("initialized interface embed errors differ (-want +got):\n%s", diff)
	}

	// Nil embedded pointer struct containing a nested struct with Rules still validates the nested struct.
	got = validateTarget(t, &round5FormWithNestedInPtrBase{Name: "Taylor"}, map[string]any{"name": "Taylor"})
	if diff := cmp.Diff(map[string][]string{"inner.code": {"The inner.code field is required."}}, got); diff != "" {
		t.Errorf("nested struct in nil pointer embed errors differ (-want +got):\n%s", diff)
	}

	// Unexported interface inside embedded struct panics in schema check.
	expectPanic(t, "unexported embedded interface", func() {
		_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
			Target: &round5WithIgnoredPolicy{},
			Data:   map[string]any{},
		})
	})
}

func TestJSONRuleRejectsNonFiniteFloatsAndFieldAndIntegerSupportDecimalAndFloat32(t *testing.T) {
	// rule.JSON rejects NaN and +/-Inf for both float64 and float32.
	for _, bad := range []any{
		math.NaN(), math.Inf(1), math.Inf(-1),
		float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)),
	} {
		if err := rule.JSON.Validate(t.Context(), validation.Field{Path: "payload", Value: bad, Present: true}); err == nil {
			t.Errorf("rule.JSON accepted non-finite %T(%v)", bad, bad)
		}
	}
	for _, good := range []any{
		float64(1.5), float32(1.5), int(7), int64(42), uint64(math.MaxUint64), numeric.MustParse("12.34"), `{"ok":true}`, true,
	} {
		if err := rule.JSON.Validate(t.Context(), validation.Field{Path: "payload", Value: good, Present: true}); err != nil {
			t.Errorf("rule.JSON rejected valid %T(%v): %v", good, good, err)
		}
	}

	// Field.Number and Field.Size handle numeric.Decimal and float32.
	decField := validation.Field{Path: "price", Value: numeric.MustParse("12.50"), Present: true}
	if n, ok := decField.Number(); !ok || n != 12.5 {
		t.Errorf("Decimal Field.Number() = (%v, %v), want (12.5, true)", n, ok)
	}
	if s, ok := decField.Size(); !ok || s != 12.5 {
		t.Errorf("Decimal Field.Size() = (%v, %v), want (12.5, true)", s, ok)
	}
	hugeDecField := validation.Field{Path: "huge", Value: numeric.MustParse("1e400"), Present: true}
	if n, ok := hugeDecField.Number(); ok {
		t.Errorf("1e400 Decimal Field.Number() = (%v, true), want false", n)
	}
	f32Field := validation.Field{Path: "ratio", Value: float32(3.5), Present: true}
	if s, ok := f32Field.Size(); !ok || s != 3.5 {
		t.Errorf("float32 Field.Size() = (%v, %v), want (3.5, true)", s, ok)
	}
	nan32Field := validation.Field{Path: "ratio", Value: float32(math.NaN()), Present: true}
	if s, ok := nan32Field.Size(); ok {
		t.Errorf("float32(NaN) Field.Size() = (%v, true), want false", s)
	}

	// rule.Integer handles numeric.Decimal (exact rational), float32, and standard Go integer types.
	type typedIntForm struct {
		Signed   int64  `json:"signed"`
		Unsigned uint64 `json:"unsigned"`
		AnyVal   any    `json:"any_val"`
	}
	var f typedIntForm
	rules := validation.For(&f,
		rule.Field(&f.Signed, rule.Integer),
		rule.Field(&f.Unsigned, rule.Integer),
		rule.Field(&f.AnyVal, rule.Integer),
	)

	// Passing values.
	for _, tc := range []map[string]any{
		{"signed": numeric.MustParse("42"), "unsigned": numeric.MustParse("9223372036854775808"), "any_val": numeric.MustParse("42.00")},
		{"signed": float32(42), "unsigned": float32(7), "any_val": int(99)},
		{"signed": int32(-5), "unsigned": uint32(10), "any_val": uint(12)},
	} {
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Type: reflect.TypeFor[typedIntForm](),
			Data: tc,
		})
		if err != nil || len(errs) != 0 {
			t.Errorf("Integer failed on valid input %v: errs=%v err=%v", tc, errs, err)
		}
	}

	// Failing values: fractional decimals (including tiny fractional beyond float64 precision),
	// out-of-range decimals, negative on unsigned, non-finite/fractional float32.
	for _, tc := range []struct {
		name string
		data map[string]any
		fail []string
	}{
		{
			name: "fractional and out-of-range decimals",
			data: map[string]any{
				"signed":   numeric.MustParse("9223372036854775808"),
				"unsigned": numeric.MustParse("-1"),
				"any_val":  numeric.MustParse("9007199254740993.0000000000000001"),
			},
			fail: []string{"signed", "unsigned", "any_val"},
		},
		{
			name: "decimal exceeding uint64 and fractional float32 and NaN float32",
			data: map[string]any{
				"signed":   float32(42.5),
				"unsigned": numeric.MustParse("18446744073709551616"),
				"any_val":  float32(math.NaN()),
			},
			fail: []string{"signed", "unsigned", "any_val"},
		},
		{
			name: "negative int on unsigned field and Inf float32",
			data: map[string]any{
				"signed":   float32(math.Inf(1)),
				"unsigned": int(-1),
				"any_val":  numeric.MustParse("1.5"),
			},
			fail: []string{"signed", "unsigned", "any_val"},
		},
	} {
		errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
			Type: reflect.TypeFor[typedIntForm](),
			Data: tc.data,
		})
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		for _, field := range tc.fail {
			if len(errs.Messages(field)) == 0 {
				t.Errorf("%s: expected %s to fail rule.Integer, got %v", tc.name, field, errs)
			}
		}
	}
}

func TestTypeOnlyFixedSizeArrayExpandsWhenOmittedOrNull(t *testing.T) {
	type fixedArrayForm struct {
		Items [2]Round5RulesInner `json:"items"`
	}
	type ptrArrayForm struct {
		Items *[2]Round5RulesInner `json:"items"`
	}
	type sometimesArrayForm struct {
		Items validation.Sometimes[[2]Round5RulesInner] `json:"items"`
	}
	type sometimesPtrArrayForm struct {
		Items validation.Sometimes[*[2]Round5RulesInner] `json:"items"`
	}

	wantBoth := map[string][]string{
		"items.0.code": {"The items.0.code field is required."},
		"items.1.code": {"The items.1.code field is required."},
	}

	// Omitted and null value arrays [2]Item expand both slots in type-only mode, matching Target mode.
	for _, data := range []map[string]any{{}, {"items": nil}} {
		gotType := validateAs(t, reflect.TypeFor[fixedArrayForm](), validation.Rules{}, data)
		gotTarget := validateTarget(t, &fixedArrayForm{}, data)
		if diff := cmp.Diff(wantBoth, gotType); diff != "" {
			t.Errorf("type-only fixedArrayForm(%v) differs (-want +got):\n%s", data, diff)
		}
		if diff := cmp.Diff(gotTarget, gotType); diff != "" {
			t.Errorf("type-only vs Target fixedArrayForm(%v) differs (-target +type):\n%s", data, diff)
		}
	}

	// Pointer arrays *[2]Item do NOT expand when omitted or null.
	for _, data := range []map[string]any{{}, {"items": nil}} {
		if got := validateAs(t, reflect.TypeFor[ptrArrayForm](), validation.Rules{}, data); len(got) != 0 {
			t.Errorf("type-only ptrArrayForm(%v) produced unexpected errors: %v", data, got)
		}
	}

	// Sometimes[[2]Item] skips when omitted, expands when present with null.
	if got := validateAs(t, reflect.TypeFor[sometimesArrayForm](), validation.Rules{}, map[string]any{}); len(got) != 0 {
		t.Errorf("omitted sometimesArrayForm produced unexpected errors: %v", got)
	}
	if got := validateAs(t, reflect.TypeFor[sometimesArrayForm](), validation.Rules{}, map[string]any{"items": nil}); cmp.Diff(wantBoth, got) != "" {
		t.Errorf("null sometimesArrayForm differs (-want +got):\n%s", cmp.Diff(wantBoth, got))
	}

	// Sometimes[*[2]Item] does NOT expand when null.
	if got := validateAs(t, reflect.TypeFor[sometimesPtrArrayForm](), validation.Rules{}, map[string]any{"items": nil}); len(got) != 0 {
		t.Errorf("null sometimesPtrArrayForm produced unexpected errors: %v", got)
	}
}

type DiamondSharedRole struct {
	Role string
}

type DiamondLeftEmbed struct {
	DiamondSharedRole
}

type DiamondRightEmbed struct {
	DiamondSharedRole
}

func (r *DiamondRightEmbed) Rules() validation.Rules {
	return validation.For(r, rule.Field(&r.Role, rule.NotIn("admin")))
}

type DiamondPtrLeftEmbed struct {
	*DiamondSharedRole
}

func TestDiamondEmbeddingPanicsInsteadOfDroppingEmbeddedRules(t *testing.T) {
	type valueDiamondForm struct {
		DiamondLeftEmbed
		DiamondRightEmbed
		Title string `json:"title"`
	}
	type ptrDiamondForm struct {
		DiamondPtrLeftEmbed
		DiamondRightEmbed
		Title string `json:"title"`
	}

	assertValidationPanics(t, `multiple fields with JSON name "Role"`, func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Type: reflect.TypeFor[valueDiamondForm](),
			Data: map[string]any{"Role": "admin", "title": "hi"},
		})
	})
	assertValidationPanics(t, `multiple fields with JSON name "Role"`, func() {
		form := valueDiamondForm{}
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Target: &form,
			Data:   map[string]any{"Role": "admin", "title": "hi"},
		})
	})
	assertValidationPanics(t, `multiple fields with JSON name "Role"`, func() {
		_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{
			Type: reflect.TypeFor[ptrDiamondForm](),
			Data: map[string]any{"Role": "admin", "title": "hi"},
		})
	})
}

func TestTypeOnlyDistinctNormalizesLowercaseRFC3339TimestampsAndDates(t *testing.T) {
	type scheduleForm struct {
		Slots []time.Time `json:"slots"`
		Days  []date.Date `json:"days"`
	}
	var f scheduleForm
	rules := validation.For(&f,
		rule.Field(&f.Slots, rule.Each(rule.Distinct)),
		rule.Field(&f.Days, rule.Each(rule.Distinct)),
	)

	// Lowercase t/z, equivalent timezone offsets, and trailing fractional zeros are duplicates.
	for _, slots := range [][]any{
		{"2026-01-02T03:04:05Z", "2026-01-02t03:04:05z"},
		{"2026-01-02t03:04:05z", "2026-01-02T05:04:05+02:00"},
		{"2026-01-02t03:04:05.000z", "2026-01-02T03:04:05Z"},
	} {
		got := validateAs(t, reflect.TypeFor[scheduleForm](), rules, map[string]any{"slots": slots})
		if len(got["slots.0"]) == 0 || len(got["slots.1"]) == 0 {
			t.Errorf("Distinct(%v) = %v, want duplicate errors on slots.0 and slots.1", slots, got)
		}
	}

	// Distinct instants (even with lowercase t/z) and distinct dates pass.
	if got := validateAs(t, reflect.TypeFor[scheduleForm](), rules, map[string]any{
		"slots": []any{"2026-01-02t03:04:05z", "2026-01-02t03:04:06z"},
		"days":  []any{"2026-01-02", "2026-01-03"},
	}); len(got) != 0 {
		t.Errorf("Distinct unique timestamps/dates returned unexpected errors: %v", got)
	}

	// Duplicate dates fail Distinct.
	gotDays := validateAs(t, reflect.TypeFor[scheduleForm](), rules, map[string]any{
		"days": []any{"2026-01-02", "2026-01-02"},
	})
	if len(gotDays["days.0"]) == 0 || len(gotDays["days.1"]) == 0 {
		t.Errorf("Distinct duplicate dates = %v, want errors on days.0 and days.1", gotDays)
	}
}

type textNumToken string

func (tk *textNumToken) UnmarshalText(text []byte) error {
	*tk = textNumToken("tok:" + strings.TrimSpace(string(text)))
	return nil
}

func (tk textNumToken) MarshalText() ([]byte, error) {
	return []byte(tk), nil
}

func TestTypeOnlyBoolAndTextUnmarshalerRulesHandleNativeIntsAndFloat32(t *testing.T) {
	type flagForm struct {
		Admin  bool           `json:"admin"`
		Flags  []bool         `json:"flags"`
		Tokens []textNumToken `json:"tokens"`
	}
	var f flagForm
	rules := validation.For(&f,
		rule.Field(&f.Admin, rule.NotIn(true)),
		rule.Field(&f.Flags, rule.DoesntContain(true)),
		rule.Field(&f.Tokens, rule.Each(rule.Distinct)),
	)

	for _, one := range []any{
		int(1), int8(1), int16(1), int32(1),
		uint(1), uint8(1), uint16(1), uint32(1),
		float32(1),
	} {
		got := validateAs(t, reflect.TypeFor[flagForm](), rules, map[string]any{
			"admin":  one,
			"flags":  []any{false, one},
			"tokens": []any{"1", one},
		})
		if len(got["admin"]) == 0 {
			t.Errorf("NotIn(true) with %T(1) passed, want failure", one)
		}
		if len(got["flags"]) == 0 {
			t.Errorf("DoesntContain(true) with %T(1) passed, want failure", one)
		}
		if len(got["tokens.0"]) == 0 || len(got["tokens.1"]) == 0 {
			t.Errorf("Distinct(TextUnmarshaler) with \"1\" and %T(1) = %v, want duplicate errors", one, got)
		}
	}
}

func TestTypeOnlyRulesHandleNativeTimeAndDateInInputData(t *testing.T) {
	utc := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	plus2 := time.Date(2026, time.January, 2, 5, 4, 5, 0, time.FixedZone("EET", 2*3600))
	later := time.Date(2026, time.January, 2, 4, 0, 0, 0, time.UTC)
	day1 := date.Date{Year: 2026, Month: time.January, Day: 2}
	day2 := date.Date{Year: 2026, Month: time.January, Day: 3}

	type scheduleForm struct {
		At       time.Time   `json:"at"`
		OtherAt  time.Time   `json:"other_at"`
		SameAt   time.Time   `json:"same_at"`
		Slots    []time.Time `json:"slots"`
		Day      date.Date   `json:"day"`
		OtherDay date.Date   `json:"other_day"`
		Days     []date.Date `json:"days"`
		AnyAt    any         `json:"any_at"`
		AnyOther any         `json:"any_other"`
		AnySlots []any       `json:"any_slots"`
		AnyDay   any         `json:"any_day"`
		AnyDays  []any       `json:"any_days"`
	}
	var f scheduleForm
	rules := validation.For(&f,
		rule.Field(&f.At, rule.NotIn("2026-01-02T03:04:05Z"), rule.Different(&f.OtherAt)),
		rule.Field(&f.SameAt, rule.Same(&f.OtherAt)),
		rule.Field(&f.Slots, rule.Each(rule.Distinct)),
		rule.Field(&f.Day, rule.NotIn("2026-01-02"), rule.Different(&f.OtherDay)),
		rule.Field(&f.Days, rule.Each(rule.Distinct)),
		rule.Field(&f.AnyAt, rule.NotIn("2026-01-02T03:04:05Z"), rule.Different(&f.AnyOther)),
		rule.Field(&f.AnySlots, rule.Each(rule.Distinct)),
		rule.Field(&f.AnyDay, rule.NotIn("2026-01-02")),
		rule.Field(&f.AnyDays, rule.Each(rule.Distinct)),
	)

	// Matching native time.Time (even in a different *time.Location) and date.Date
	// must fail NotIn, Different, and Distinct, while passing Same.
	got := validateAs(t, reflect.TypeFor[scheduleForm](), rules, map[string]any{
		"at":        plus2,
		"other_at":  utc,
		"same_at":   plus2,
		"slots":     []any{utc, plus2},
		"day":       day1,
		"other_day": day1,
		"days":      []any{day1, day1},
		"any_at":    plus2,
		"any_other": utc,
		"any_slots": []any{utc, plus2},
		"any_day":   day1,
		"any_days":  []any{day1, day1},
	})
	for _, field := range []string{"at", "slots.0", "slots.1", "day", "days.0", "days.1", "any_at", "any_slots.0", "any_slots.1", "any_day", "any_days.0", "any_days.1"} {
		if len(got[field]) == 0 {
			t.Errorf("expected validation failure on %q, got %v", field, got)
		}
	}
	if len(got["at"]) < 2 {
		t.Errorf("expected both NotIn and Different failures on at, got %v", got["at"])
	}
	if len(got["day"]) < 2 {
		t.Errorf("expected both NotIn and Different failures on day, got %v", got["day"])
	}
	if len(got["any_at"]) < 2 {
		t.Errorf("expected both NotIn and Different failures on any_at, got %v", got["any_at"])
	}
	if len(got["same_at"]) != 0 {
		t.Errorf("Same on equal instants in different locations failed: %v", got["same_at"])
	}

	// Distinct native time.Time and date.Date values must pass NotIn, Different, and Distinct.
	if got := validateAs(t, reflect.TypeFor[scheduleForm](), rules, map[string]any{
		"at":        later,
		"other_at":  utc,
		"same_at":   plus2,
		"slots":     []any{utc, later},
		"day":       day2,
		"other_day": day1,
		"days":      []any{day1, day2},
		"any_at":    later,
		"any_other": utc,
		"any_slots": []any{utc, later},
		"any_day":   day2,
		"any_days":  []any{day1, day2},
	}); len(got) != 0 {
		t.Errorf("distinct native time.Time/date.Date values returned unexpected errors: %v", got)
	}
}
