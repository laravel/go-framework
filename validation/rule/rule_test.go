package rule_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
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

// validate returns each failing field's messages.
func validate(t *testing.T, rules validation.Rules, data map[string]any) map[string][]string {
	t.Helper()

	return validateAs(t, reflect.TypeFor[order](), rules, data)
}

// validateAs validates data that binds to typ, or to any keys when typ is
// nil.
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

func TestRules(t *testing.T) {
	for _, test := range []struct {
		name  string
		rules validation.Rules
		data  map[string]any
		want  map[string][]string
	}{
		{
			name:  "required fails missing, null, and blank values",
			rules: validation.Rules{"name": {rule.Required}, "bio": {rule.Required}, "email": {rule.Required}},
			data:  map[string]any{"bio": nil, "email": "   "},
			want: map[string][]string{
				"name":  {"The name field is required."},
				"bio":   {"The bio field is required."},
				"email": {"The email field is required."},
			},
		},
		{
			name:  "required passes zero and false",
			rules: validation.Rules{"age": {rule.Required}, "agree": {rule.Required}},
			data:  map[string]any{"age": 0.0, "agree": false},
			want:  map[string][]string{},
		},
		{
			name:  "other rules skip a missing or null field",
			rules: validation.Rules{"bio": {rule.Max(3)}, "email": {rule.Email}},
			data:  map[string]any{"bio": nil},
			want:  map[string][]string{},
		},
		{
			name:  "max measures text in characters, not bytes",
			rules: validation.Rules{"name": {rule.Max(5)}},
			data:  map[string]any{"name": "héllo"},
			want:  map[string][]string{},
		},
		{
			name:  "max measures a number field by its value, even from a form",
			rules: validation.Rules{"age": {rule.Max(120)}, "name": {rule.Max(2)}},
			data:  map[string]any{"age": "150", "name": "150"},
			want: map[string][]string{
				"age":  {"The age field must not be greater than 120."},
				"name": {"The name field must not be greater than 2 characters."},
			},
		},
		{
			name:  "min counts a list's items",
			rules: validation.Rules{"tags": {rule.Min(2)}},
			data:  map[string]any{"tags": []any{"go"}},
			want:  map[string][]string{"tags": {"The tags field must have at least 2 items."}},
		},
		{
			name:  "a field of type any is measured by its value",
			rules: validation.Rules{"anything": {rule.Max(3)}},
			data:  map[string]any{"anything": 10.0},
			want:  map[string][]string{"anything": {"The anything field must not be greater than 3."}},
		},
		{
			name: "wildcards name each item, and messages name its path",
			rules: validation.Rules{
				"items.*.sku":      {rule.Required},
				"items.*.quantity": {rule.Between(1, 99)},
			},
			data: map[string]any{"items": []any{
				map[string]any{"sku": "A", "quantity": 1.0},
				map[string]any{"quantity": 150.0},
			}},
			want: map[string][]string{
				"items.1.sku":      {"The items.1.sku field is required."},
				"items.1.quantity": {"The items.1.quantity field must be between 1 and 99."},
			},
		},
		{
			name:  "a wildcard over no items checks nothing",
			rules: validation.Rules{"items.*.sku": {rule.Required}},
			data:  map[string]any{},
			want:  map[string][]string{},
		},
		{
			name:  "every rule that fails reports, until a presence rule fails",
			rules: validation.Rules{"name": {rule.Min(5), rule.Alpha}, "email": {rule.Required, rule.Email}},
			data:  map[string]any{"name": "ab1"},
			want: map[string][]string{
				"name":  {"The name field must be at least 5 characters.", "The name field must only contain letters."},
				"email": {"The email field is required."},
			},
		},
		{
			name:  "bail stops at the field's first failure",
			rules: validation.Rules{"name": {rule.Bail, rule.Min(5), rule.Alpha}},
			data:  map[string]any{"name": "ab1"},
			want:  map[string][]string{"name": {"The name field must be at least 5 characters."}},
		},
		{
			name:  "required if applies only when the other field matches",
			rules: validation.Rules{"street": {rule.RequiredIf("delivery", "ship")}},
			data:  map[string]any{"delivery": "ship"},
			want:  map[string][]string{"street": {"The street field is required when delivery is ship."}},
		},
		{
			name:  "required if passes when the other field differs",
			rules: validation.Rules{"street": {rule.RequiredIf("delivery", "ship")}},
			data:  map[string]any{"delivery": "pickup"},
			want:  map[string][]string{},
		},
		{
			name:  "confirmed compares with the _confirmation field",
			rules: validation.Rules{"password": {rule.Confirmed}},
			data:  map[string]any{"password": "secret", "password_confirmation": "secrets"},
			want:  map[string][]string{"password": {"The password field confirmation does not match."}},
		},
		{
			name:  "distinct marks every repeated item",
			rules: validation.Rules{"tags.*": {rule.Distinct}},
			data:  map[string]any{"tags": []any{"go", "php", "go"}},
			want: map[string][]string{
				"tags.0": {"The tags.0 field has a duplicate value."},
				"tags.2": {"The tags.2 field has a duplicate value."},
			},
		},
		{
			name:  "in checks every item of a list",
			rules: validation.Rules{"tags": {rule.In("go", "rust")}},
			data:  map[string]any{"tags": []any{"go", "php"}},
			want:  map[string][]string{"tags": {"The selected tags is invalid."}},
		},
		{
			name:  "in compares a number with its value, not its String method",
			rules: validation.Rules{"status": {rule.In(draft, published)}},
			data:  map[string]any{"status": 1.0},
			want:  map[string][]string{},
		},
		{
			name:  "in compares a value that marshals as text with its text",
			rules: validation.Rules{"plan": {rule.In(basic, pro)}},
			data:  map[string]any{"plan": "pro"},
			want:  map[string][]string{},
		},
		{
			name:  "a wildcard in another field's path stands for the same item",
			rules: validation.Rules{"items.*.price": {rule.GT("items.*.cost")}},
			data: map[string]any{"items": []any{
				map[string]any{"price": 5.0, "cost": 3.0},
				map[string]any{"price": 5.0, "cost": 8.0},
			}},
			want: map[string][]string{"items.1.price": {"The items.1.price field must be greater than 8."}},
		},
		{
			name:  "dates compare with another field's",
			rules: validation.Rules{"ends_on": {rule.Date, rule.After("starts_on")}},
			data:  map[string]any{"starts_on": "2026-03-01", "ends_on": "2026-02-28"},
			want:  map[string][]string{"ends_on": {"The ends on field must be a date after starts on."}},
		},
		{
			name:  "date rejects a day that doesn't exist",
			rules: validation.Rules{"starts_on": {rule.Date}},
			data:  map[string]any{"starts_on": "2026-02-29"},
			want:  map[string][]string{"starts_on": {"The starts on field must be a valid date."}},
		},
		{
			name:  "gte compares numbers by value",
			rules: validation.Rules{"maximum": {rule.GTE("minimum")}},
			data:  map[string]any{"minimum": "10", "maximum": "9"},
			want:  map[string][]string{"maximum": {"The maximum field must be greater than or equal to 10."}},
		},
		{
			name:  "email rejects a display name",
			rules: validation.Rules{"email": {rule.Email}},
			data:  map[string]any{"email": "Taylor <taylor@example.com>"},
			want:  map[string][]string{"email": {"The email field must be a valid email address."}},
		},
		{
			name:  "starts with lists the prefixes",
			rules: validation.Rules{"name": {rule.StartsWith("+1", "+44")}},
			data:  map[string]any{"name": "+33 1"},
			want:  map[string][]string{"name": {"The name field must start with one of the following: +1, +44."}},
		},
		{
			name:  "decimal counts places",
			rules: validation.Rules{"anything": {rule.Decimal(2)}},
			data:  map[string]any{"anything": "9.9"},
			want:  map[string][]string{"anything": {"The anything field must have 2 decimal places."}},
		},
		{
			name:  "numeric fails text that isn't a finite number",
			rules: validation.Rules{"anything": {rule.Numeric}, "name": {rule.Numeric}},
			data:  map[string]any{"anything": "Infinity", "name": "NaN"},
			want: map[string][]string{
				"anything": {"The anything field must be a number."},
				"name":     {"The name field must be a number."},
			},
		},
		{
			name:  "integer passes text with white space around a whole number, as Bind does",
			rules: validation.Rules{"anything": {rule.Integer}, "name": {rule.Integer}, "email": {rule.Integer}},
			data:  map[string]any{"anything": " 42", "name": "\t42\n", "email": "4 2"},
			want:  map[string][]string{"email": {"The email field must be an integer."}},
		},
		{
			name:  "integer fails leading zeros and numbers past int64, as PHP's filter_var does",
			rules: validation.Rules{"tags.*": {rule.Integer}},
			data:  map[string]any{"tags": []any{"0", "-0", "+42", "-7", "042", "00", "-042", 1e20, 42.0}},
			want: map[string][]string{
				"tags.4": {"The tags.4 field must be an integer."},
				"tags.5": {"The tags.5 field must be an integer."},
				"tags.6": {"The tags.6 field must be an integer."},
				"tags.7": {"The tags.7 field must be an integer."},
			},
		},
		{
			name:  "a camel case path reads as lowercase words",
			rules: validation.Rules{"firstName": {rule.Required}, "starts_on": {rule.Required}},
			data:  map[string]any{},
			want: map[string][]string{
				"firstName": {"The first name field is required."},
				"starts_on": {"The starts on field is required."},
			},
		},
		{
			name:  "present if fails a missing field, but not one sent empty",
			rules: validation.Rules{"street": {rule.PresentIf("delivery", "ship")}, "bio": {rule.PresentIf("delivery", "ship")}},
			data:  map[string]any{"delivery": "ship", "bio": nil},
			want:  map[string][]string{"street": {"The street field must be present when delivery is ship."}},
		},
		{
			name:  "present unless names the values it was given",
			rules: validation.Rules{"street": {rule.PresentUnless("delivery", "pickup")}},
			data:  map[string]any{"delivery": "ship"},
			want:  map[string][]string{"street": {"The street field must be present unless delivery is pickup."}},
		},
		{
			name:  "present with all counts a field sent empty as present",
			rules: validation.Rules{"street": {rule.PresentWithAll("delivery", "email")}, "name": {rule.PresentWithAll("delivery", "bio")}},
			data:  map[string]any{"delivery": "ship", "email": nil},
			want:  map[string][]string{"street": {"The street field must be present when delivery / email are present."}},
		},
		{
			name:  "missing with fails a field sent empty when another is sent as null",
			rules: validation.Rules{"name": {rule.MissingWith("email", "bio")}},
			data:  map[string]any{"name": "", "bio": nil},
			want:  map[string][]string{"name": {"The name field must be missing when email / bio is present."}},
		},
		{
			name:  "missing if passes when the other field differs",
			rules: validation.Rules{"name": {rule.MissingIf("delivery", "ship")}, "street": {rule.MissingUnless("delivery", "ship")}},
			data:  map[string]any{"delivery": "pickup", "name": "Taylor", "street": ""},
			want:  map[string][]string{"street": {"The street field must be missing unless delivery is ship."}},
		},
		{
			name:  "allowed keys fails a key it doesn't list",
			rules: validation.Rules{"preferences": {rule.AllowedKeys("theme", "locale")}},
			data:  map[string]any{"preferences": map[string]any{"theme": "dark", "admin": "1"}},
			want:  map[string][]string{"preferences": {"The preferences field must only contain the following keys: theme, locale."}},
		},
		{
			name:  "required keys fails without every key, and allowed keys passes a subset",
			rules: validation.Rules{"preferences": {rule.AllowedKeys("theme", "locale"), rule.RequiredKeys("theme")}},
			data:  map[string]any{"preferences": map[string]any{"locale": "en"}},
			want:  map[string][]string{"preferences": {"The preferences field must contain entries for: theme."}},
		},
		{
			name: "a prohibited rule that fails doesn't stop the field's later rules",
			rules: validation.Rules{
				"email":    {rule.Prohibited, rule.Email},
				"street":   {rule.ProhibitedIf("delivery", "pickup"), rule.Email},
				"name":     {rule.Prohibits("street"), rule.Email},
				"password": {rule.Missing, rule.Email},
			},
			data: map[string]any{"delivery": "pickup", "email": "abc", "street": "abc", "name": "abc", "password": "abc"},
			want: map[string][]string{
				"email":    {"The email field is prohibited.", "The email field must be a valid email address."},
				"street":   {"The street field is prohibited when delivery is pickup.", "The street field must be a valid email address."},
				"name":     {"The name field prohibits street from being present.", "The name field must be a valid email address."},
				"password": {"The password field must be missing."},
			},
		},
		{
			name:  "a field shows each message once",
			rules: validation.Rules{"name": {rule.Max(3), rule.Max(3)}, "tags.*": {rule.Max(3)}, "tags.0": {rule.Max(3)}},
			data:  map[string]any{"name": "Taylor", "tags": []any{"toolong"}},
			want: map[string][]string{
				"name":   {"The name field must not be greater than 3 characters."},
				"tags.0": {"The tags.0 field must not be greater than 3 characters."},
			},
		},
		{
			name:  "prohibits passes when the field is an empty slice or map",
			rules: validation.Rules{"tags": {rule.Prohibits("name")}, "preferences": {rule.Prohibits("name")}},
			data:  map[string]any{"tags": []any{}, "preferences": map[string]any{}, "name": "Taylor"},
			want:  map[string][]string{},
		},
		{
			name:  "accepted passes a checked box",
			rules: validation.Rules{"agree": {rule.Accepted}},
			data:  map[string]any{"agree": "on"},
			want:  map[string][]string{},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if diff := cmp.Diff(test.want, validate(t, test.rules, test.data)); diff != "" {
				t.Errorf("errors differ (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFieldsAreOrderedLikeTheStruct(t *testing.T) {
	failed, err := validation.Validator{Rules: validation.Rules{
		"email":            {rule.Required},
		"name":             {rule.Required},
		"items.*.quantity": {rule.Min(1)},
		"items.*.sku":      {rule.Required},
	}}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"items": []any{
			map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0},
			map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0},
			map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0},
			map[string]any{"quantity": 0.0}, map[string]any{"quantity": 0.0},
		}},
		Type: reflect.TypeFor[order](),
	})
	if err != nil {
		t.Fatal(err)
	}

	var paths []string
	for _, field := range failed {
		paths = append(paths, field.Field)
	}
	// items.10 follows items.9, and sku follows quantity as in the struct.
	want := "name,items.0.sku,items.0.quantity,items.1.sku"
	if got := strings.Join(paths[:4], ","); got != want {
		t.Errorf("fields begin %s, want %s", got, want)
	}
	if got := strings.Join(paths[len(paths)-3:], ","); got != "items.10.sku,items.10.quantity,email" {
		t.Errorf("fields end %s", got)
	}
}

func TestMessagesAndLabelsReplaceTheDefaults(t *testing.T) {
	failed, err := validation.Validator{
		Rules: validation.Rules{
			"name":           {rule.Required, rule.Min(3)},
			"items.*.sku":    {rule.Required},
			"items.*.tags.*": {rule.Required},
			"email":          {rule.Required},
		},
		Messages: validation.Messages{
			"name.required":           "Tell us your name.",
			"items.*.sku.required":    "Item #:position needs a SKU.",
			"items.*.tags.*.required": "Item #:position has a blank tag.",
		},
		Labels: validation.Labels{"email": "email address"},
	}.Validate(t.Context(), validation.Input{
		Data: map[string]any{"items": []any{map[string]any{}, map[string]any{"tags": []any{nil, "go"}}}},
		Type: reflect.TypeFor[order](),
	})
	if err != nil {
		t.Fatal(err)
	}

	want := validation.Errors{
		{Field: "name", Messages: []string{"Tell us your name."}},
		{Field: "items.0.sku", Messages: []string{"Item #1 needs a SKU."}},
		{Field: "items.1.sku", Messages: []string{"Item #2 needs a SKU."}},
		{Field: "items.1.tags.0", Messages: []string{"Item #2 has a blank tag."}},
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

func (importedUser) Rules() validation.Rules {
	return validation.Rules{"name": {rule.Required}, "email": {rule.Required}}
}

func (importedUser) Labels() validation.Labels { return validation.Labels{"email": "email address"} }

func (importedUser) Messages() validation.Messages {
	return validation.Messages{"name.required": "Every row needs a name."}
}

func TestAValidatorReadsTheRulesLabelsAndMessagesOfItsType(t *testing.T) {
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

	// The validator's own fields replace the type's.
	failed, err = validation.Validator{
		Rules:  validation.Rules{"email": {rule.Required}},
		Labels: validation.Labels{"email": "work email"},
	}.Validate(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	want = validation.Errors{{Field: "email", Messages: []string{"The work email field is required."}}}
	if diff := cmp.Diff(want, failed); diff != "" {
		t.Errorf("errors with the validator's own rules and labels differ (-want +got):\n%s", diff)
	}
}

func TestAllowedKeysNamesTheUnexpectedKeys(t *testing.T) {
	failed, err := validation.Validator{
		Rules:    validation.Rules{"preferences": {rule.AllowedKeys("theme")}},
		Messages: validation.Messages{"allowed_keys": "Unknown :attribute: :unexpected."},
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

func TestCustomRules(t *testing.T) {
	reserved := rule.Func(func(_ context.Context, field validation.Field) error {
		if field.String() == "admin" {
			return field.Fail("The :attribute is reserved.")
		}
		return nil
	})
	broken := errors.New("the coupon service is down")
	failing := rule.Func(func(context.Context, validation.Field) error { return broken })

	got := validate(t, validation.Rules{"name": {reserved}}, map[string]any{"name": "admin"})
	if diff := cmp.Diff(map[string][]string{"name": {"The name is reserved."}}, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}

	_, err := validation.Validator{Rules: validation.Rules{"name": {failing}}}.Validate(t.Context(), validation.Input{Data: map[string]any{"name": "x"}})
	if !errors.Is(err, broken) {
		t.Errorf("a rule's own error came back as %v, want it wrapped", err)
	}
}

func TestAMisspelledRuleKeyPanics(t *testing.T) {
	defer func() {
		if value := recover(); value == nil || !strings.Contains(value.(string), `"nmae"`) {
			t.Errorf("recovered %v, want a panic that names the key", value)
		}
	}()

	validate(t, validation.Rules{"nmae": {rule.Required}}, nil)
}

type plainLabels struct {
	Body string `json:"body"`
}

func (plainLabels) Labels() map[string]string { return map[string]string{"body": "message"} }

type plainMessages struct {
	Body string `json:"body"`
}

func (plainMessages) Rules() validation.Rules { return validation.Rules{"body": {rule.Required}} }

func (plainMessages) Messages() map[string]string {
	return map[string]string{"body.required": "Write a :attribute."}
}

type plainRules struct {
	Reply plainMessages `json:"reply"`
	Note  struct {
		Body string `json:"body"`
	} `json:"note"`
}

func (plainRules) Rules() map[string][]validation.Rule { return nil }

func TestFormMethodsOfTheWrongTypePanicRatherThanBeingIgnored(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[plainLabels]():   "func (rule_test.plainLabels) Labels() validation.Labels",
		reflect.TypeFor[plainMessages](): "func (rule_test.plainMessages) Messages() validation.Messages",
		reflect.TypeFor[plainRules]():    "func (rule_test.plainRules) Rules() validation.Rules",
	} {
		func() {
			defer func() {
				if value := recover(); value == nil || !strings.Contains(fmt.Sprint(value), want) {
					t.Errorf("validating a %s recovered %v, want a panic that names %s", typ, value, want)
				}
			}()
			_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{Type: typ, Data: map[string]any{}})
		}()
	}
}

func TestDistinctChecksALongListQuickly(t *testing.T) {
	tags := make([]any, 20_000)
	for i := range tags {
		tags[i] = strconv.Itoa(i)
	}
	tags[len(tags)-1] = "0"

	done := make(chan map[string][]string, 1)
	go func() { done <- validate(t, validation.Rules{"tags.*": {rule.Distinct}}, map[string]any{"tags": tags}) }()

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

	rules := validation.Rules{
		"later":    {rule.AfterToday},
		"from":     {rule.TodayOrAfter},
		"earlier":  {rule.BeforeToday},
		"until":    {rule.TodayOrBefore},
		"until_at": {rule.TodayOrBefore},
		"text":     {rule.Date, rule.AfterToday},
	}
	data := map[string]any{
		"later":    "2026-03-16",
		"from":     "2026-03-16",
		"earlier":  "2026-03-16",
		"until":    "2026-03-17",
		"until_at": "2026-03-16T01:00:00+02:00",
		"text":     "tomorrow",
	}
	failed, err := validation.Validator{Rules: rules}.Validate(client.Context(), validation.Input{Data: data})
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
	failed, _ = validation.Validator{Rules: rules}.Validate(client.Context(), validation.Input{Data: data})
	if want := []string{"The from field must be a date after or equal to today."}; !slices.Equal(failed.Messages("from"), want) || len(failed) != 1 {
		t.Errorf("errors = %v, want only from to fail", failed)
	}
}

func TestDateComparisonsNeedTwoValuesOfOneKind(t *testing.T) {
	got := validateAs(t, nil, validation.Rules{
		"ends_on":  {rule.After("starts_on")},
		"ends_at":  {rule.AfterOrEqual("starts_on")},
		"local_at": {rule.After("starts_at")},
		"bad":      {rule.Before("starts_on")},
	}, map[string]any{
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
	got := validateAs(t, nil, validation.Rules{
		"exact":    {rule.Decimal(2)},
		"range":    {rule.DecimalBetween(1, 3)},
		"tenths":   {rule.MultipleOf(0.1)},
		"pairs":    {rule.MultipleOf(2)},
		"tiny":     {rule.MultipleOf(0.3)},
		"floating": {rule.MultipleOf(0.3)},
	}, map[string]any{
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

func (shipment) Rules() validation.Rules {
	return validation.Rules{
		"note":            {rule.Required},
		"shipping.street": {rule.Max(5)},
	}
}

type address struct {
	Street     string `json:"street"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
}

func (address) Rules() validation.Rules {
	return validation.Rules{
		"street":      {rule.Required, rule.Alpha},
		"postal_code": {rule.RequiredIf("country", "US")},
	}
}

func (address) Labels() validation.Labels {
	return validation.Labels{"postal_code": "ZIP code"}
}

type line struct {
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
	Cost     float64 `json:"cost"`
}

func (line) Rules() validation.Rules {
	return validation.Rules{
		"quantity": {rule.Between(1, 99)},
		"price":    {rule.GT("cost")},
	}
}

func (line) Messages() validation.Messages {
	return validation.Messages{"quantity.between": "Order from :min to :max."}
}

type account struct {
	Password     string `json:"password"`
	Confirmation string `json:"password_confirmation"`
}

func (*account) Rules() validation.Rules {
	return validation.Rules{"password": {rule.Confirmed}}
}

func (*account) Messages() validation.Messages {
	return validation.Messages{"confirmed": "The passwords don't match."}
}

func TestNestedStructsCheckTheirFieldsWithTheirOwnRules(t *testing.T) {
	got := validateAs(t, reflect.TypeFor[shipment](), shipment{}.Rules(), map[string]any{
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

	got = validateAs(t, reflect.TypeFor[shipment](), shipment{}.Rules(), map[string]any{
		"note":     "Leave at the door.",
		"shipping": map[string]any{"country": "US"},
		"billing":  map[string]any{"street": "Main", "country": "US"},
		"account":  map[string]any{"password": "secret"},
	})
	want = map[string][]string{
		"shipping.street":      {"The shipping.street field is required."},
		"shipping.postal_code": {"The ZIP code field is required when shipping.country is US."},
		"billing.postal_code":  {"The ZIP code field is required when billing.country is US."},
		"account.password":     {"The passwords don't match."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

func TestConditionalRulesMatchBooleansAndNumbersAsFormsSendThem(t *testing.T) {
	got := validateAs(t, nil, validation.Rules{
		"checked":   {rule.RequiredIf("checked_box", true)},
		"one":       {rule.RequiredIf("one_box", true)},
		"json":      {rule.RequiredIf("json_box", true)},
		"unchecked": {rule.RequiredIf("unchecked_box", true)},
		"off":       {rule.ProhibitedIf("off_box", false)},
		"count":     {rule.RequiredIf("count_text", 2)},
		"text":      {rule.RequiredIf("text_box", "true")},
	}, map[string]any{
		"checked_box":   "on",
		"one_box":       "1",
		"json_box":      true,
		"unchecked_box": "off",
		"off_box":       "0",
		"off":           "set",
		"count_text":    "2",
		"text_box":      "on",
	})
	want := map[string][]string{
		"checked": {"The checked field is required when checked box is on."},
		"one":     {"The one field is required when one box is 1."},
		"json":    {"The json field is required when json box is true."},
		"off":     {"The off field is prohibited when off box is 0."},
		"count":   {"The count field is required when count text is 2."},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errors differ (-want +got):\n%s", diff)
	}
}

type invoice struct {
	Currency string        `json:"currency"`
	Lines    []invoiceLine `json:"lines"`
}

func (invoice) Rules() validation.Rules {
	return validation.Rules{"currency": {rule.Required}}
}

type invoiceLine struct {
	Currency string `json:"currency"`
}

func (invoiceLine) Rules() validation.Rules {
	return validation.Rules{"currency": {rule.Func(func(_ context.Context, f validation.Field) error {
		if f.Input()["currency"] != f.Value {
			return f.Fail("The :attribute must be " + f.Input()["currency"].(string) + ".")
		}
		return nil
	})}}
}

func TestANestedStructsRuleMayReadTheWholeInput(t *testing.T) {
	got := validateAs(t, reflect.TypeFor[invoice](), invoice{}.Rules(), map[string]any{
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

func (menu) Rules() validation.Rules {
	return validation.Rules{"items": {rule.Required}}
}

type menuItem struct {
	Title    string     `json:"title"`
	Children []menuItem `json:"children"`
}

func (menuItem) Rules() validation.Rules {
	return validation.Rules{"title": {rule.Required}}
}

func TestANestedStructsRulesApplyAtEveryDepthOfATree(t *testing.T) {
	got := validateAs(t, reflect.TypeFor[menu](), menu{}.Rules(), map[string]any{"items": []any{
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

func (playlist) Rules() validation.Rules {
	return validation.Rules{"tracks": {rule.Required}}
}

type track struct {
	Artists []string `json:"artists"`
}

func (track) Rules() validation.Rules {
	return validation.Rules{"artists.*": {rule.Distinct}}
}

func TestDistinctInANestedStructsRulesComparesWithinTheStruct(t *testing.T) {
	got := validateAs(t, reflect.TypeFor[playlist](), playlist{}.Rules(), map[string]any{"tracks": []any{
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

type customCheckout struct {
	Shipping address `json:"shipping"`
	Billing  address `json:"billing"`
	Lines    []line  `json:"lines"`
}

func (customCheckout) Labels() validation.Labels {
	return validation.Labels{"shipping.postal_code": "shipping ZIP code"}
}

func (customCheckout) Messages() validation.Messages {
	return validation.Messages{"lines.*.quantity.between": "Choose :min to :max units."}
}

func TestEnclosingFormLabelsAndMessagesOverrideNestedStructs(t *testing.T) {
	failed, err := validation.Validator{}.Validate(t.Context(), validation.Input{
		Type: reflect.TypeFor[customCheckout](),
		Data: map[string]any{
			"shipping": map[string]any{"street": "Main", "country": "US"},
			"billing":  map[string]any{"street": "Oak", "country": "US"},
			"lines":    []any{map[string]any{"quantity": 0.0, "price": 5.0, "cost": 3.0}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got := map[string][]string{}
	for field, messages := range failed.All() {
		got[field] = messages
	}
	want := map[string][]string{
		"shipping.postal_code": {"The shipping ZIP code field is required when shipping.country is US."},
		"billing.postal_code":  {"The ZIP code field is required when billing.country is US."},
		"lines.0.quantity":     {"Choose 1 to 99 units."},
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
			failed, err := validation.Validator{
				Rules: validation.Rules{"attachment": {rule.Mimes(test.types...)}},
			}.Validate(t.Context(), validation.Input{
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

func (mapMember) Rules() validation.Rules {
	return validation.Rules{
		"role":        {rule.Required, rule.In("member", "admin")},
		"invite_code": {rule.RequiredIf("role", "admin")},
		"password":    {rule.Confirmed},
		"nickname":    {rule.Min(3)},
	}
}

func (mapMember) Labels() validation.Labels {
	return validation.Labels{"invite_code": "invite code"}
}

func (mapMember) Messages() validation.Messages {
	return validation.Messages{"role.in": "Pick member or admin."}
}

type mapMembersForm struct {
	Users map[string]*mapMember `json:"users"`
}

type mapTracksForm struct {
	Tracks map[string]track `json:"tracks"`
}

type mapRootRulesForm struct {
	Users map[string]struct {
		Role                 string `json:"role"`
		InviteCode           string `json:"invite_code"`
		Password             string `json:"password"`
		PasswordConfirmation string `json:"password_confirmation"`
	} `json:"users"`
}

func (mapRootRulesForm) Rules() validation.Rules {
	return validation.Rules{
		"users.*.invite_code": {rule.RequiredIf("users.*.role", "admin")},
		"users.*.password":    {rule.Confirmed},
	}
}

func (mapRootRulesForm) Labels() validation.Labels {
	return validation.Labels{"users.*.role": "member role"}
}

func TestMapKeysWithDotsAsterisksAndEmptyStrings(t *testing.T) {
	t.Run("pointer struct, cross-field rules, Sometimes, labels, and messages survive dots in map keys", func(t *testing.T) {
		got := validateAs(t, reflect.TypeFor[mapMembersForm](), nil, map[string]any{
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
			"users..invite_code":    {"The invite code field is required when users..role is admin."},
			"users.a.b.invite_code": {"The invite code field is required when users.a.b.role is admin."},
			"users.a.b.password":    {"The users.a.b.password field confirmation does not match."},
			"users.a.b.nickname":    {"The users.a.b.nickname field must be at least 3 characters."},
			"users.c.d.role":        {"Pick member or admin."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("root form wildcard cross-field rules and labels survive dots and empty keys", func(t *testing.T) {
		got := validateAs(t, reflect.TypeFor[mapRootRulesForm](), nil, map[string]any{
			"users": map[string]any{
				"a.b": map[string]any{
					"role":                  "admin",
					"invite_code":           "",
					"password":              "secret123",
					"password_confirmation": "nope",
				},
				"": map[string]any{
					"role":        "admin",
					"invite_code": "",
				},
			},
		})
		want := map[string][]string{
			"users..invite_code":    {"The users..invite code field is required when member role is admin."},
			"users.a.b.invite_code": {"The users.a.b.invite code field is required when member role is admin."},
			"users.a.b.password":    {"The users.a.b.password field confirmation does not match."},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("distinct in nested struct survives dots and literal asterisk map keys", func(t *testing.T) {
		got := validateAs(t, reflect.TypeFor[mapTracksForm](), nil, map[string]any{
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

	failed, err := validation.Validator{
		Rules:    validation.Rules{"tags.*": {rule.Min(1)}},
		Labels:   validation.Labels{"tags.*": "tag #:position"},
		Messages: validation.Messages{"tags.*.min": ":Attribute must be at least :min."},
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
