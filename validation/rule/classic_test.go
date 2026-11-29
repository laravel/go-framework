package rule_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

// The fixtures in testdata hold the errors that Laravel's PHP framework
// reports for each rule and input, as the request decoder sees the input.
// Each test builds the same rules in Go and compares every field's
// messages.

// fixture is one case of a fixture file.
type fixture map[string]any

func (f fixture) text(key string) string {
	text, _ := f[key].(string)
	return text
}

func (f fixture) list(key string) []any {
	list, _ := f[key].([]any)
	return list
}

func (f fixture) texts(key string) []string {
	var texts []string
	for _, value := range f.list(key) {
		texts = append(texts, value.(string))
	}
	return texts
}

func (f fixture) input() map[string]any {
	input, _ := f["input"].(map[string]any)
	return input
}

func (f fixture) nullable() bool {
	nullable, _ := f["nullable"].(bool)
	return nullable
}

func (f fixture) expected() map[string][]string {
	errors, ok := f["expected_errors"].(map[string]any)
	if !ok {
		errors, _ = f["errors"].(map[string]any)
	}
	expected := map[string][]string{}
	for field, messages := range errors {
		for _, message := range messages.([]any) {
			expected[field] = append(expected[field], message.(string))
		}
	}
	return expected
}

// requestNumbers decodes numbers as a request does: a float64, or an int64
// for a whole number a float64 can't hold exactly. It sets float when a
// number is written as PHP writes a float that it turns into different
// text, such as 1.0, which PHP reads as "1" and a request as 1, or
// 100000000000000.0, which PHP reads as "1.0E+14".
func requestNumbers(float *bool) json.Options {
	return json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, value *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		if integer, err := strconv.ParseInt(string(raw), 10, 64); err == nil && (integer > 1<<53 || integer < -1<<53) {
			*value = integer
			return nil
		}
		number, err := strconv.ParseFloat(string(raw), 64)
		digits := strings.Trim(strings.ReplaceAll(strings.TrimLeft(string(raw), "-"), ".", ""), "0")
		if strings.ContainsAny(string(raw), ".eE") && (strconv.FormatFloat(number, 'f', -1, 64) != string(raw) || len(digits) > 14) {
			*float = true
		}
		*value = number
		return err
	}))
}

// fixtures returns the cases of a fixture file, without those whose input
// has a float that PHP reads differently from a request.
func fixtures(t *testing.T, name string) []fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var values []jsontext.Value
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	for _, value := range values {
		var f fixture
		var parts map[string]jsontext.Value
		var float, ignored bool
		if err := json.Unmarshal(value, &f, requestNumbers(&ignored)); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(value, &parts); err != nil {
			t.Fatal(err)
		}
		var input any
		if err := json.Unmarshal(parts["input"], &input, requestNumbers(&float)); err != nil {
			t.Fatal(err)
		}
		if !float {
			cases = append(cases, f)
		}
	}
	return cases
}

// classic is the Validator and input a fixture describes.
type classic struct {
	field    string
	rules    []validation.Rule
	labels   validation.Labels
	messages validation.Messages
	typ      reflect.Type
}

// check compares each fixture's errors with the errors of the Validator
// that build returns for it. build returns false to skip a case whose rule
// Go can't express.
//
// The rules skip a null field unless they are implicit, as though every
// field were nullable, so a case that sends null for a field that isn't
// nullable is skipped.
func check(t *testing.T, name string, build func(f fixture) (classic, bool)) {
	t.Helper()
	var failures []string
	ran := 0
	for _, f := range fixtures(t, name) {
		c, ok := build(f)
		if !ok {
			continue
		}
		if value, present := f.input()[c.field]; present && value == nil && !f.nullable() {
			continue
		}

		ran++
		v := validation.Validator{Rules: validation.Rules{c.field: c.rules}, Labels: c.labels, Messages: c.messages}
		failed, err := v.Validate(context.Background(), validation.Input{Data: f.input(), Type: c.typ, Invalid: bound(c.typ, f.input())})
		if err != nil {
			t.Fatal(err)
		}
		actual := map[string][]string{}
		for field, messages := range failed.All() {
			actual[field] = messages
		}
		if diff := cmp.Diff(f.expected(), actual); diff != "" {
			raw, _ := json.Marshal(f)
			failures = append(failures, fmt.Sprintf("%s (-want +got):\n%s", raw, diff))
		}
	}
	if ran == 0 {
		t.Fatalf("no cases of %s ran", name)
	}
	if len(failures) > 0 {
		t.Errorf("%d of %d cases of %s differ:\n%s", len(failures), ran, name, strings.Join(failures, "\n"))
	}
}

// bound returns the fields that a request's Bind would refuse for typ:
// those of its float64 fields that hold something other than a number.
func bound(typ reflect.Type, input map[string]any) map[jsontext.Pointer]validation.Failure {
	invalid := map[jsontext.Pointer]validation.Failure{}
	if typ == nil {
		return invalid
	}
	for i := range typ.NumField() {
		field := typ.Field(i)
		name := strings.TrimSuffix(field.Tag.Get("json"), ",omitzero")
		value, present := input[name]
		text, isText := value.(string)
		if field.Type.Kind() != reflect.Float64 || !present || value == nil || isText && strings.TrimSpace(text) == "" {
			continue
		}
		if _, ok := (validation.Field{Value: value}).Number(); !ok {
			invalid[jsontext.Pointer("").AppendToken(name)] = validation.Failure{Rule: "numeric"}
		}
	}
	return invalid
}

// numbers returns a struct whose fields of the given json names are
// float64s, so size rules measure their values.
func numbers(names ...string) reflect.Type {
	fields := make([]reflect.StructField, len(names))
	for i, name := range names {
		fields[i] = reflect.StructField{Name: "F" + strconv.Itoa(i), Type: reflect.TypeFor[float64](), Tag: reflect.StructTag(`json:"` + name + `"`)}
	}
	return reflect.StructOf(fields)
}

func number(value any) float64 {
	return value.(float64)
}

func integer(value any) int {
	return int(value.(float64))
}

// textField is a struct whose test_value field is a string, so size rules
// count its characters.
var textField = reflect.StructOf([]reflect.StructField{{Name: "TestValue", Type: reflect.TypeFor[string](), Tag: `json:"test_value"`}})

func TestCatalogMatchesClassic(t *testing.T) {
	check(t, "catalog", func(f fixture) (classic, bool) {
		args := f.list("args")
		other := func() string { return args[0].(string) }
		value := func() (string, bool) {
			text, ok := args[1].(string)
			return text, ok
		}
		c := classic{field: "test_value", labels: validation.Labels{}}
		for field, label := range f["labels"].(map[string]any) {
			c.labels[field] = label.(string)
		}

		var r validation.Rule
		switch f.text("rule") {
		case "filled":
			r = rule.Filled
		case "present":
			r = rule.Present
		case "missing":
			r = rule.Missing
		case "prohibited":
			r = rule.Prohibited
		case "accepted":
			r = rule.Accepted
		case "declined":
			r = rule.Declined
		case "required":
			r = rule.Required
		case "string":
			r = rule.String
		case "confirmed":
			r = rule.Confirmed
		case "ascii":
			r = rule.ASCII
		case "alpha":
			r = rule.Alpha
		case "alpha_dash":
			r = rule.AlphaDash
		case "alpha_num":
			r = rule.AlphaNum
		case "lowercase":
			r = rule.Lowercase
		case "uppercase":
			r = rule.Uppercase
		case "hex_color":
			r = rule.HexColor
		case "ip":
			r = rule.IP
		case "ipv4":
			r = rule.IPv4
		case "ipv6":
			r = rule.IPv6
		case "mac_address":
			r = rule.MACAddress
		case "json":
			r = rule.JSON
		case "uuid":
			r = rule.UUID
		case "ulid":
			r = rule.ULID
		case "base64":
			r = rule.Base64
		case "min_length":
			c.typ = textField
			c.rules = []validation.Rule{rule.String, rule.Min(number(args[0]))}
			return c, true
		case "max_length":
			c.typ = textField
			c.rules = []validation.Rule{rule.String, rule.Max(number(args[0]))}
			return c, true
		case "digits":
			r = rule.Digits(integer(args[0]))
		case "min_digits":
			r = rule.MinDigits(integer(args[0]))
		case "max_digits":
			r = rule.MaxDigits(integer(args[0]))
		case "digits_between":
			r = rule.DigitsBetween(integer(args[0]), integer(args[1]))
		case "same", "different":
			// A map[string]any has no order, so two objects with the same
			// fields in another order are the same here.
			if _, object := f.input()["test_value"].(map[string]any); object {
				return c, false
			}
			r = rule.Same(other())
			if f.text("rule") == "different" {
				r = rule.Different(other())
			}
		case "required_if_accepted":
			r = rule.RequiredIfAccepted(other())
		case "required_if_declined":
			r = rule.RequiredIfDeclined(other())
		case "prohibited_if_accepted":
			r = rule.ProhibitedIfAccepted(other())
		case "prohibited_if_declined":
			r = rule.ProhibitedIfDeclined(other())
		case "required_with":
			r = rule.RequiredWith(f.texts("args")...)
		case "required_with_all":
			r = rule.RequiredWithAll(f.texts("args")...)
		case "required_without":
			r = rule.RequiredWithout(f.texts("args")...)
		case "required_without_all":
			r = rule.RequiredWithoutAll(f.texts("args")...)
		case "present_with":
			r = rule.PresentWith(f.texts("args")...)
		case "present_with_all":
			r = rule.PresentWithAll(f.texts("args")...)
		case "missing_with":
			r = rule.MissingWith(f.texts("args")...)
		case "missing_with_all":
			r = rule.MissingWithAll(f.texts("args")...)
		case "prohibits":
			r = rule.Prohibits(f.texts("args")...)
		case "starts_with":
			r = rule.StartsWith(f.texts("args")...)
		case "ends_with":
			r = rule.EndsWith(f.texts("args")...)
		case "doesnt_start_with":
			r = rule.DoesntStartWith(f.texts("args")...)
		case "doesnt_end_with":
			r = rule.DoesntEndWith(f.texts("args")...)
		case "one_of":
			r = rule.In(f.texts("args")...)
		case "not_one_of":
			r = rule.NotIn(f.texts("args")...)
		default:
			conditional := map[string]func(string, ...string) validation.Rule{
				"accepted_if":       rule.AcceptedIf[string],
				"declined_if":       rule.DeclinedIf[string],
				"present_if":        rule.PresentIf[string],
				"present_unless":    rule.PresentUnless[string],
				"missing_if":        rule.MissingIf[string],
				"missing_unless":    rule.MissingUnless[string],
				"required_if":       rule.RequiredIf[string],
				"required_unless":   rule.RequiredUnless[string],
				"prohibited_if":     rule.ProhibitedIf[string],
				"prohibited_unless": rule.ProhibitedUnless[string],
			}[f.text("rule")]
			if conditional == nil {
				panic("unknown fixture rule " + f.text("rule"))
			}
			expected, ok := value()
			if !ok {
				return c, false
			}
			r = conditional(other(), expected)
		}
		c.rules = []validation.Rule{r}
		return c, true
	})
}

func TestComparisonsMatchClassic(t *testing.T) {
	check(t, "comparisons", func(f fixture) (classic, bool) {
		compare := map[string]func(string) validation.Rule{"gt": rule.GT, "gte": rule.GTE, "lt": rule.LT, "lte": rule.LTE}[f.text("rule")]
		return classic{
			field:  "maximum",
			rules:  []validation.Rule{compare("minimum")},
			labels: validation.Labels{"maximum": "Maximum price", "minimum": "Minimum price"},
			typ:    numbers("maximum", "minimum"),
		}, true
	})
}

func TestNumericBoundsMatchClassic(t *testing.T) {
	check(t, "numeric", func(f fixture) (classic, bool) {
		args := f.list("args")
		bound := func(i int) (float64, bool) {
			if text, ok := args[i].(string); ok {
				// A bound past float64's precision can't be a Go number.
				n, err := strconv.ParseFloat(text, 64)
				return n, err == nil && strconv.FormatFloat(n, 'f', -1, 64) == text
			}
			return number(args[i]), true
		}
		low, ok := bound(0)
		if !ok {
			return classic{}, false
		}
		var r validation.Rule
		switch f.text("rule") {
		case "min_value":
			r = rule.Min(low)
		case "max_value":
			r = rule.Max(low)
		case "between":
			high, ok := bound(1)
			if !ok {
				return classic{}, false
			}
			r = rule.Between(low, high)
		}
		return classic{field: "quantity", rules: []validation.Rule{r}, labels: validation.Labels{"quantity": "Quantity"}, typ: numbers("quantity")}, true
	})
}

func TestDecimalsMatchClassic(t *testing.T) {
	check(t, "decimals", func(f fixture) (classic, bool) {
		args := f.list("args")
		var r validation.Rule
		switch {
		case f.text("rule") == "multiple_of":
			r = rule.MultipleOf(number(args[0]))
		case len(args) == 1:
			r = rule.Decimal(integer(args[0]))
		default:
			r = rule.DecimalBetween(integer(args[0]), integer(args[1]))
		}
		return classic{field: "amount", rules: []validation.Rule{r}, labels: validation.Labels{"amount": "Amount"}}, true
	})
}

func TestMembershipMatchesClassic(t *testing.T) {
	check(t, "membership", func(f fixture) (classic, bool) {
		r := rule.Contains(f.texts("values")...)
		if f.text("rule") == "doesnt_contain" {
			r = rule.DoesntContain(f.texts("values")...)
		}
		return classic{field: "value", rules: []validation.Rule{r}, labels: validation.Labels{"value": "Values"}}, true
	})
}

func TestShapesMatchClassic(t *testing.T) {
	check(t, "shapes", func(f fixture) (classic, bool) {
		c := classic{field: "value", labels: validation.Labels{"value": "Preferences"}}
		switch f.text("rule") {
		case "list":
			// A map has no order, so it can't tell {"1":…,"0":…}, which
			// isn't a list, from {"0":…,"1":…}, which is.
			if object, ok := f.input()["value"].(map[string]any); ok && len(object) > 1 {
				return c, false
			}
			c.rules = []validation.Rule{rule.List}
		case "allowed_keys":
			// A map has no order, so the keys that :unexpected names can't
			// follow the request's order when there are several.
			if object, ok := f.input()["value"].(map[string]any); ok && len(object) > 1 && f.text("message") != "" {
				return c, false
			}
			c.rules = []validation.Rule{rule.AllowedKeys(f.texts("keys")...)}
		case "required_keys":
			c.rules = []validation.Rule{rule.RequiredKeys(f.texts("keys")...)}
		}
		if message := f.text("message"); message != "" {
			c.messages = validation.Messages{"value." + f.text("rule"): message}
		}
		return c, true
	})
}

func TestPatternsMatchClassic(t *testing.T) {
	check(t, "patterns", func(f fixture) (classic, bool) {
		var r validation.Rule
		switch argument := f["argument"]; f.text("rule") {
		case "uuid":
			r = rule.UUID
			if argument != nil {
				r = rule.UUIDVersion(integer(argument))
			}
		case "regex":
			r = rule.Regex(argument.(string))
		case "not_regex":
			r = rule.NotRegex(argument.(string))
		}
		return classic{field: "value", rules: []validation.Rule{r}, labels: validation.Labels{"value": "Value"}}, true
	})
}

func TestAddressesMatchClassic(t *testing.T) {
	check(t, "addresses", func(f fixture) (classic, bool) {
		r := rule.Email
		if f.text("rule") == "url" {
			r = rule.URL
			if schemes := f.texts("schemes"); len(schemes) > 0 {
				r = rule.URLSchemes(schemes...)
			}
		}
		return classic{field: "contact", rules: []validation.Rule{r}, labels: validation.Labels{"contact": "Contact address"}}, true
	})
}

var dateComparisons = map[string]func(string) validation.Rule{
	"after":           rule.After,
	"after_or_equal":  rule.AfterOrEqual,
	"before":          rule.Before,
	"before_or_equal": rule.BeforeOrEqual,
}

func TestDatesMatchClassic(t *testing.T) {
	check(t, "dates", func(f fixture) (classic, bool) {
		r := rule.Date
		if f.text("rule") != "date" {
			r = dateComparisons[f.text("rule")]("starts_on")
		}
		return classic{field: "event_date", rules: []validation.Rule{r}, labels: validation.Labels{"event_date": "Event date", "starts_on": "Start date"}}, true
	})
}

func TestDateTimesMatchClassic(t *testing.T) {
	check(t, "datetime", func(f fixture) (classic, bool) {
		rules := []validation.Rule{rule.Bail, rule.DateTime}
		if f.text("rule") != "datetime" {
			rules = append(rules, dateComparisons[f.text("rule")]("starts_at"))
		}
		return classic{field: "event_time", rules: rules, labels: validation.Labels{"event_time": "Event time", "starts_at": "Start time"}}, true
	})
}
