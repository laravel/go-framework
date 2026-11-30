package dbrule_test

import (
	"context"
	"math"
	"reflect"
	"testing"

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

	// Typed fields coerce native Go ints and float32 cleanly via Validator.
	type typedRow struct {
		Signed   int64           `json:"signed"`
		Unsigned uint64          `json:"unsigned"`
		Active   bool            `json:"active"`
		Amount   numeric.Decimal `json:"amount"`
		Code     customTextCode  `json:"code"`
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

	var f typedRow
	rules := validation.For(&f,
		rule.Field(&f.Signed, capture("signed")),
		rule.Field(&f.Unsigned, capture("unsigned")),
		rule.Field(&f.Active, capture("active")),
		rule.Field(&f.Amount, capture("amount")),
		rule.Field(&f.Code, capture("code")),
	)

	errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Type: reflect.TypeFor[typedRow](),
		Data: map[string]any{
			"signed":   int32(-42),
			"unsigned": uint16(99),
			"active":   int(1),
			"amount":   int16(250),
			"code":     uint8(7),
		},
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

	// Also check float32 coercion into int64, bool, Decimal, and TextUnmarshaler.
	captured = map[string]any{}
	errs, err = validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
		Type: reflect.TypeFor[typedRow](),
		Data: map[string]any{
			"signed":   float32(12),
			"unsigned": float32(34),
			"active":   float32(1),
			"amount":   float32(12.5),
			"code":     float32(5),
		},
	})
	if err != nil || len(errs) > 0 {
		t.Fatalf("Validate(float32) failed: err=%v errs=%v", err, errs)
	}
	if captured["signed"] != int64(12) || captured["unsigned"] != uint64(34) || captured["active"] != true || captured["code"] != customTextCode("code:5") {
		t.Errorf("float32 coerced QueryValues = %#v", captured)
	}
}
