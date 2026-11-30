package dbrule_test

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/internal/dbrule"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type customTextCode string

func (c *customTextCode) UnmarshalText(text []byte) error {
	*c = customTextCode("code:" + string(text))
	return nil
}

func (c customTextCode) MarshalText() ([]byte, error) {
	return []byte(c), nil
}

func TestQueryValueSupportsNativeIntsAndFloat32(t *testing.T) {
	// Untyped fields accept all native Go integer types and finite float32.
	for _, in := range []any{
		int(1), int8(2), int16(3), int32(4), int64(5),
		uint(6), uint8(7), uint16(8), uint32(9), uint64(10),
		float32(1.5),
	} {
		got, ok := dbrule.QueryValue(validation.Field{Value: in})
		if !ok || !reflect.DeepEqual(got, in) {
			t.Errorf("QueryValue(untyped %T(%v)) = (%v, %v), want (%v, true)", in, in, got, ok, in)
		}
	}

	// Non-finite float32 and uint exceeding MaxInt64 are rejected.
	for _, bad := range []any{float32(math.NaN()), float32(math.Inf(1)), uint64(math.MaxInt64) + 1} {
		if got, ok := dbrule.QueryValue(validation.Field{Value: bad}); ok {
			t.Errorf("QueryValue(%T(%v)) = (%v, true), want false", bad, bad, got)
		}
	}

	// Bound struct fields return their exact Go types cleanly via direct-struct Validator.
	type typedRow struct {
		Signed   int64           `json:"signed"`
		Unsigned uint64          `json:"unsigned"`
		Active   bool            `json:"active"`
		Amount   numeric.Decimal `json:"amount"`
		Code     customTextCode  `json:"code"`
		Ratio    float32         `json:"ratio"`
	}

	captured := map[string]any{}
	capture := func(key string) validation.Rule {
		return rule.Func(func(_ context.Context, f validation.Field) error {
			val, ok := dbrule.QueryValue(f)
			if !ok {
				return f.Fail("could not extract query value")
			}
			captured[key] = val
			return nil
		})
	}

	row := typedRow{
		Signed:   -42,
		Unsigned: 99,
		Active:   true,
		Amount:   numeric.MustParse("250"),
		Code:     customTextCode("code:7"),
		Ratio:    float32(1.5),
	}
	rules := validation.For(&row,
		rule.Field(&row.Signed, capture("signed")),
		rule.Field(&row.Unsigned, capture("unsigned")),
		rule.Field(&row.Active, capture("active")),
		rule.Field(&row.Amount, capture("amount")),
		rule.Field(&row.Code, capture("code")),
		rule.Field(&row.Ratio, capture("ratio")),
	)

	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Target: &row,
	})
	if err != nil || len(errs) > 0 {
		t.Fatalf("Validate failed: err=%v errs=%v", err, errs)
	}
	if captured["signed"] != int64(-42) {
		t.Errorf("signed QueryValue = %#v, want int64(-42)", captured["signed"])
	}
	if captured["unsigned"] != uint64(99) {
		t.Errorf("unsigned QueryValue = %#v, want uint64(99)", captured["unsigned"])
	}
	if captured["active"] != true {
		t.Errorf("active QueryValue = %#v, want true", captured["active"])
	}
	if dec, ok := captured["amount"].(numeric.Decimal); !ok || dec.String() != "250" {
		t.Errorf("amount QueryValue = %#v, want Decimal(250)", captured["amount"])
	}
	if captured["code"] != customTextCode("code:7") {
		t.Errorf("code QueryValue = %#v, want customTextCode(\"code:7\")", captured["code"])
	}
	if captured["ratio"] != float32(1.5) {
		t.Errorf("ratio QueryValue = %#v, want float32(1.5)", captured["ratio"])
	}
}

func TestQueryValueSupportsNativeTimeAndDate(t *testing.T) {
	when := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	day := date.Date{Year: 2026, Month: time.January, Day: 2}

	if got, ok := dbrule.QueryValue(validation.Field{Value: when}); !ok || !when.Equal(got.(time.Time)) {
		t.Errorf("QueryValue(untyped time.Time) = (%#v, %v), want (%v, true)", got, ok, when)
	}
	if got, ok := dbrule.QueryValue(validation.Field{Value: day}); !ok || got != day {
		t.Errorf("QueryValue(untyped date.Date) = (%#v, %v), want (%v, true)", got, ok, day)
	}

	type eventRow struct {
		At      time.Time `json:"at"`
		Day     date.Date `json:"day"`
		BadNum  float64   `json:"bad_num"`
		BigUint uint64    `json:"big_uint"`
		List    []string  `json:"list"`
	}

	captured := map[string]any{}
	rejected := map[string]bool{}
	inspect := func(key string) validation.Rule {
		return rule.Func(func(_ context.Context, f validation.Field) error {
			if val, ok := dbrule.QueryValue(f); ok {
				captured[key] = val
			} else {
				rejected[key] = true
			}
			return nil
		})
	}

	row := eventRow{
		At:      when,
		Day:     day,
		BadNum:  math.NaN(),
		BigUint: uint64(math.MaxInt64) + 1,
		List:    []string{"a"},
	}
	rules := validation.For(&row,
		rule.Field(&row.At, inspect("at")),
		rule.Field(&row.Day, inspect("day")),
		rule.Field(&row.BadNum, inspect("bad_num")),
		rule.Field(&row.BigUint, inspect("big_uint")),
		rule.Field(&row.List, inspect("list")),
	)

	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Target: &row,
	})
	if err != nil || len(errs) > 0 {
		t.Fatalf("Validate failed: err=%v errs=%v", err, errs)
	}
	if gotAt, ok := captured["at"].(time.Time); !ok || !gotAt.Equal(when) {
		t.Errorf("typed time.Time QueryValue = %#v, want %v", captured["at"], when)
	}
	if captured["day"] != day {
		t.Errorf("typed date.Date QueryValue = %#v, want %v", captured["day"], day)
	}
	for _, key := range []string{"bad_num", "big_uint", "list"} {
		if !rejected[key] {
			t.Errorf("expected %s to be rejected, captured=%#v", key, captured[key])
		}
	}
}
