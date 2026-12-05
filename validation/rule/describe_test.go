package rule_test

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type reserved struct{}

func (reserved) Validate(context.Context, validation.Field) error { return nil }
func (reserved) RuleName() string                                 { return "reserved" }

func TestDescribeNamesARuleAndItsArguments(t *testing.T) {
	var other string
	tests := []struct {
		rule   validation.Rule
		name   string
		params []any
	}{
		{rule.Required, "required", nil},
		{rule.Email, "email", nil},
		{rule.Max(255), "max", []any{255}},
		{rule.Min(0.5), "min", []any{0.5}},
		{rule.Between(13, 120), "between", []any{13, 120}},
		{rule.Size(uint8(4)), "size", []any{uint8(4)}},
		{rule.MultipleOf(5), "multiple_of", []any{5}},
		{rule.In("draft", "published"), "in", []any{"draft", "published"}},
		{rule.In(draft, published), "in", []any{draft, published}},
		{rule.NotIn(1, 2), "not_in", []any{1, 2}},
		{rule.Regex(`\A[a-z]+\z`), "regex", []any{`\A[a-z]+\z`}},
		{rule.UUIDVersion(7), "uuid", []any{7}},
		{rule.URLSchemes("https"), "url", []any{"https"}},
		{rule.StartsWith("a", "b"), "starts_with", []any{"a", "b"}},
		{rule.DigitsBetween(4, 6), "digits_between", []any{4, 6}},
		{rule.Decimal(2), "decimal", []any{2}},
		{rule.DateFormat("2006-01-02"), "date_format", []any{"2006-01-02"}},
		{rule.Mimes("pdf"), "mimes", []any{"pdf"}},
		{rule.AllowedKeys("theme"), "allowed_keys", []any{"theme"}},
		{rule.Same(&other), "same", nil},
		{rule.Max(10).Message("Too long."), "max", []any{10}},
		{rule.Message(rule.Min(2), "Too short."), "min", []any{2}},
		{rule.Unique("users", "email").Ignore(1), "unique", []any{"users", "email"}},
		{rule.Exists("teams", "id"), "exists", []any{"teams", "id"}},
		{rule.Password.Min(12), "password", nil},
		{rule.Bail, "bail", nil},
		{reserved{}, "reserved", nil},
		{rule.Func(func(context.Context, validation.Field) error { return nil }), "custom", nil},
	}
	for _, test := range tests {
		name, params := rule.Describe(test.rule)
		if name != test.name {
			t.Errorf("Describe(%#v) name = %q, want %q", test.rule, name, test.name)
		}
		if diff := cmp.Diff(test.params, params); diff != "" {
			t.Errorf("Describe(%s) params (-want +got):\n%s", test.name, diff)
		}
	}
}

func TestDescribedArgumentsCantChangeTheRule(t *testing.T) {
	max := rule.Max(3)
	_, params := rule.Describe(max)
	params[0] = 1

	if _, again := rule.Describe(max); again[0] != 3 {
		t.Errorf("Describe(Max(3)) after editing a copy = %v, want [3]", again)
	}
}

type signup struct {
	Name    string   `json:"name"`
	Email   string   `json:"email"`
	Tags    []string `json:"tags"`
	Address struct {
		City string `json:"city"`
	} `json:"address"`
	Company string `json:"company"`
}

func (s *signup) Rules() validation.Rules {
	return validation.For(s,
		rule.Field(&s.Name, rule.Required, rule.Max(255)).Label("full name"),
		rule.Field(&s.Email, rule.Required, rule.Email),
		rule.Field(&s.Tags, rule.Max(3), rule.Each(rule.Min(2))),
		rule.Field(&s.Address.City, rule.When(true, rule.Required), rule.When(false, rule.Min(9))),
		rule.Field(&s.Company),
	)
}

func TestRulesListTheirFieldsInOrder(t *testing.T) {
	type field struct {
		Path  string
		Rules []string
	}
	var got []field
	for path, rules := range new(signup).Rules().Fields() {
		f := field{Path: path}
		for _, r := range rules {
			name, _ := rule.Describe(r)
			f.Rules = append(f.Rules, name)
		}
		got = append(got, f)
	}

	want := []field{
		{"name", []string{"required", "max"}},
		{"email", []string{"required", "email"}},
		{"tags", []string{"max"}},
		{"tags.*", []string{"min"}},
		{"address.city", []string{"required"}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Fields() (-want +got):\n%s", diff)
	}
}

func TestRulesLabelTheirFields(t *testing.T) {
	rules := new(signup).Rules()

	if got := rules.Label("name"); got != "full name" {
		t.Errorf(`Label("name") = %q, want "full name"`, got)
	}
	if got := rules.Label("email"); got != "" {
		t.Errorf(`Label("email") = %q, want ""`, got)
	}
}

func TestFieldsStopWhenAskedTo(t *testing.T) {
	var paths []string
	for path := range new(signup).Rules().Fields() {
		paths = append(paths, path)
		break
	}

	if diff := cmp.Diff([]string{"name"}, paths); diff != "" {
		t.Errorf("paths (-want +got):\n%s", diff)
	}
}
