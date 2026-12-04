package rule_test

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

// TestRulesCheckNumbersExactly checks size, comparison, and format rules on every numeric type a field may bind, past float64 precision and range.
func TestRulesCheckNumbersExactly(t *testing.T) {
	t.Run("exact numeric bounds avoid float64 precision loss", func(t *testing.T) {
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

		f = bigBounds{
			MaxInt:     9007199254740993,
			MinInt:     9007199254740992,
			BetweenInt: 9007199254740995,
			SizeInt:    9007199254740992,
			MultInt:    9007199254740992,
			MaxUint:    18446744073709551615,
			MaxDec:     numeric.MustParse("100.00000000000000001"),
			MinDec:     numeric.MustParse("99.99999999999999999"),
		}
		failed := mustValidate(t, rules, validation.Input{
			Target: &f,
		})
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
	})

	t.Run("large numeric decimal exceeding float64 range", func(t *testing.T) {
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
			t.Fatalf("expected 1e400 < 1e500 and > 100 to pass, got errs=%v", errs)
		}

		// Failing bounds: Max(100), Between(0, 100), Size(100), GT(limit), GTE(limit) must all fail on 1e400 < 1e500.
		failRules := validation.For(&f,
			rule.Field(&f.Amount, rule.Max(100), rule.Between(0, 100), rule.Size(100), rule.GT(&f.Limit), rule.GTE(&f.Limit)),
		)
		errs = mustValidate(t, failRules, validation.Input{
			Data:   map[string]any{"amount": "1e400", "limit": "1e500"},
			Target: &target,
		})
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
		errs = mustValidate(t, negRules, validation.Input{
			Data:   map[string]any{"amount": "-1e400", "limit": "1e400"},
			Target: &negTarget,
		})
		if len(errs) != 0 {
			t.Fatalf("expected -1e400 <= 0 and < 1e400 to pass, got errs=%v", errs)
		}

		// Direct-struct validation (Data == nil) also handles numeric.Decimal > 1.8e308.
		errs = mustValidate(t, passRules, validation.Input{
			Target: &target,
		})
		if len(errs) != 0 {
			t.Fatalf("expected direct-struct 1e400 < 1e500 to pass, got errs=%v", errs)
		}
	})

	t.Run("big int numeric size and comparison rules", func(t *testing.T) {
		type form struct {
			Small   big.Int   `json:"small"`
			TooBig  big.Int   `json:"too_big"`
			Ptr     *big.Int  `json:"ptr"`
			Other   big.Int   `json:"other"`
			Odd     big.Int   `json:"odd"`
			Items   []big.Int `json:"items"`
			SameRef big.Int   `json:"same_ref"`
		}

		overUint64, _ := new(big.Int).SetString("18446744073709551616", 10)
		hugeOdd, _ := new(big.Int).SetString("999999999999999999999999999999999999999", 10)
		f := form{
			Small:   *big.NewInt(42),
			TooBig:  *overUint64,
			Ptr:     big.NewInt(100),
			Other:   *big.NewInt(50),
			Odd:     *hugeOdd,
			Items:   []big.Int{*big.NewInt(7), *big.NewInt(7)},
			SameRef: *big.NewInt(42),
		}
		rules := validation.For(&f,
			rule.Field(&f.Small, rule.Numeric, rule.Integer, rule.JSON, rule.Min(1), rule.Max(uint64(18446744073709551615)), rule.Between(10, 50), rule.Size(42), rule.MultipleOf(2), rule.In(42), rule.Same(&f.SameRef), rule.LT(&f.Other)),
			rule.Field(&f.TooBig, rule.Max(uint64(18446744073709551615))),
			rule.Field(&f.Ptr, rule.Numeric, rule.Integer, rule.GT(&f.Other), rule.Different(&f.Small)),
			rule.Field(&f.Odd, rule.MultipleOf(2)),
			rule.Field(&f.Items, rule.Each(rule.Distinct)),
		)

		errs := mustValidate(t, rules, validation.Input{Target: &f})

		want := map[string][]string{
			"too_big": {"The too big field must not be greater than 18446744073709551615."},
			"odd":     {"The odd field must be a multiple of 2."},
			"items.0": {"The items.0 field has a duplicate value."},
			"items.1": {"The items.1 field has a duplicate value."},
		}
		got := map[string][]string{}
		for field, msgs := range errs.All() {
			got[field] = msgs
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("big.Int errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("na n and Inf rejected in direct validator calls", func(t *testing.T) {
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

			f.A, f.B = bad, 10.0
			errs := mustValidate(t, rules, validation.Input{
				Target: &f,
			})
			if len(errs.Messages("a")) != 3 {
				t.Errorf("value %T(%v): expected Numeric, Min, and Max to fail on a, got %v", bad, bad, errs.Messages("a"))
			}
			if len(errs.Messages("b")) == 0 {
				t.Errorf("value %T(%v): expected GT to fail when compared against non-finite a, got %v", bad, bad, errs)
			}
		}
	})

	t.Run("JSON rule rejects non finite floats and field and integer support decimal and float32", func(t *testing.T) {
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
		for _, tc := range []typedIntForm{
			{Signed: 42, Unsigned: 9223372036854775808, AnyVal: numeric.MustParse("42.00")},
			{Signed: 42, Unsigned: 7, AnyVal: int(99)},
			{Signed: -5, Unsigned: 10, AnyVal: uint(12)},
			{Signed: 1, Unsigned: 2, AnyVal: float32(7)},
		} {
			errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
				Target: &tc,
			})
			if err != nil || len(errs) != 0 {
				t.Errorf("Integer failed on valid input %+v: errs=%v err=%v", tc, errs, err)
			}
		}

		// Failing values on untyped any: fractional decimals (including tiny fractional beyond float64 precision),
		// out-of-range decimals, non-finite/fractional float32, and uint64 > MaxInt64.
		for _, bad := range []any{
			numeric.MustParse("9223372036854775808"),
			numeric.MustParse("9007199254740993.0000000000000001"),
			numeric.MustParse("18446744073709551616"),
			numeric.MustParse("1.5"),
			float32(42.5),
			float32(math.NaN()),
			float32(math.Inf(1)),
			uint64(math.MaxInt64) + 1,
		} {
			row := typedIntForm{AnyVal: bad}
			errs := mustValidate(t, rules, validation.Input{
				Target: &row,
			})
			if len(errs.Messages("any_val")) == 0 {
				t.Errorf("expected %T(%v) to fail rule.Integer, got %v", bad, bad, errs)
			}
		}
	})

	t.Run("defined primitive types work across all rules", func(t *testing.T) {
		type customStr string
		type customInt int
		type customBool bool
		type customFloat float64

		type form struct {
			JSONStr    customStr   `json:"json_str"`
			JSONBad    customStr   `json:"json_bad"`
			JSONInt    customInt   `json:"json_int"`
			JSONTrue   customBool  `json:"json_true"`
			JSONFalse  customBool  `json:"json_false"`
			JSONFloat  customFloat `json:"json_float"`
			IntOK      customStr   `json:"int_ok"`
			IntBadLead customStr   `json:"int_bad_lead"`
			IntBadFrac customStr   `json:"int_bad_frac"`
			StartDate  customStr   `json:"start_date"`
			EndDate    customStr   `json:"end_date"`
			SameDate   customStr   `json:"same_date"`
			StartTS    customStr   `json:"start_ts"`
			EndTS      customStr   `json:"end_ts"`
			PastDate   customStr   `json:"past_date"`
			FutureDate customStr   `json:"future_date"`
			BigOddStr  customStr   `json:"big_odd_str"`
		}

		client := laraveltest.New(t, laravel.Options{})
		client.TravelTo(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
		ctx := client.Context()

		f := form{
			JSONStr:    `{"ok":true}`,
			JSONBad:    `{bad`,
			JSONInt:    42,
			JSONTrue:   true,
			JSONFalse:  false,
			JSONFloat:  1.5,
			IntOK:      "42",
			IntBadLead: "042",
			IntBadFrac: "42.5",
			StartDate:  "2026-06-10",
			EndDate:    "2026-06-20",
			SameDate:   "2026-06-10",
			StartTS:    "2026-06-10T10:00:00Z",
			EndTS:      "2026-06-20T10:00:00Z",
			PastDate:   "2026-06-01",
			FutureDate: "2026-06-30",
			BigOddStr:  "9007199254740993",
		}
		rules := validation.For(&f,
			rule.Field(&f.JSONStr, rule.JSON),
			rule.Field(&f.JSONBad, rule.JSON),
			rule.Field(&f.JSONInt, rule.JSON),
			rule.Field(&f.JSONTrue, rule.JSON),
			rule.Field(&f.JSONFalse, rule.JSON),
			rule.Field(&f.JSONFloat, rule.JSON),
			rule.Field(&f.IntOK, rule.Integer),
			rule.Field(&f.IntBadLead, rule.Integer),
			rule.Field(&f.IntBadFrac, rule.Integer),
			rule.Field(&f.StartDate, rule.Date, rule.Before(&f.EndDate), rule.BeforeOrEqual(&f.SameDate), rule.DateEquals(&f.SameDate)),
			rule.Field(&f.EndDate, rule.Date, rule.After(&f.StartDate), rule.AfterOrEqual(&f.StartDate)),
			rule.Field(&f.StartTS, rule.DateTime, rule.Before(&f.EndTS)),
			rule.Field(&f.EndTS, rule.DateTime, rule.After(&f.StartTS)),
			rule.Field(&f.PastDate, rule.BeforeToday, rule.TodayOrBefore),
			rule.Field(&f.FutureDate, rule.AfterToday, rule.TodayOrAfter),
			rule.Field(&f.BigOddStr, rule.MultipleOf(2)),
		)

		errs, err := validation.Validator{Rules: rules}.Validate(ctx, validation.Input{Target: &f})
		if err != nil {
			t.Fatal(err)
		}

		wantFailed := map[string]bool{
			"json_bad":     true,
			"json_false":   true,
			"int_bad_lead": true,
			"int_bad_frac": true,
			"big_odd_str":  true,
		}
		gotFailed := map[string]bool{}
		for field := range errs.All() {
			gotFailed[field] = true
		}
		if diff := cmp.Diff(wantFailed, gotFailed); diff != "" {
			t.Errorf("failed fields differ (-want +got):\n%s\nfull errors: %v", diff, errs)
		}
	})

	t.Run("hardened URL numeric exponent when message and scalar membership", func(t *testing.T) {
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
				errs := mustValidate(t, validation.For(f, rule.Field(&f.Link, rule.URL)), validation.Input{
					Data:   map[string]any{"link": raw},
					Target: f,
				})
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
			errs := mustValidate(t, rules, validation.Input{
				Data:   map[string]any{},
				Target: f,
			})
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
				Items []any  `json:"items"`
				Raw   string `json:"raw"`
			}
			f := &form{}
			rules := validation.For(f,
				rule.Field(&f.Items, rule.Each(rule.Distinct, rule.Max(100))),
				rule.Field(&f.Raw, rule.Numeric),
			)
			// Validation must finish quickly without OOM on "1e1000000000" or "1/2".
			for _, bad := range []string{"1e1000000000", "1/2", "1_000", "0x1p10"} {
				f.Items = []any{bad, 1.0}
				f.Raw = bad
				errs := mustValidate(t, rules, validation.Input{
					Target: f,
				})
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
			errs := mustValidate(t, rules, validation.Input{
				Data:   map[string]any{"rate": 1.0, "count": 1.0, "ok": 1.0},
				Target: f,
			})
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
			errs := mustValidate(t, rules, validation.Input{
				Data: map[string]any{
					"tags":  []any{""},
					"codes": []any{"ab"},
				},
				Target: f,
			})
			if got := errs.Messages("tags.0"); len(got) != 1 || got[0] != "Provide tag." {
				t.Fatalf("tags.0 errors = %v, want [Provide tag.]", got)
			}
			if got := errs.Messages("codes.0"); len(got) != 1 || got[0] != "Each code needs 3 chars." {
				t.Fatalf("codes.0 errors = %v, want [Each code needs 3 chars.]", got)
			}
		})

		t.Run("Integer rejects malformed multi-sign strings on any and string fields", func(t *testing.T) {
			type form struct {
				Raw  string `json:"raw"`
				Text any    `json:"text"`
			}
			f := &form{}
			rules := validation.For(f,
				rule.Field(&f.Raw, rule.Integer),
				rule.Field(&f.Text, rule.Integer),
			)
			for _, bad := range []string{"-------0", "-+-+0", "++0", "--0", "--1", "+-1"} {
				f.Raw, f.Text = bad, bad
				errs := mustValidate(t, rules, validation.Input{
					Target: f,
				})
				if len(errs.Messages("raw")) == 0 {
					t.Errorf("rule.Integer accepted %q for string field", bad)
				}
				if len(errs.Messages("text")) == 0 {
					t.Errorf("rule.Integer accepted %q for any field", bad)
				}
			}
			for _, okVal := range []string{"0", "-0", "+0", "42", "+42"} {
				f.Raw, f.Text = okVal, okVal
				errs, err := validation.Validator{Rules: rules}.Validate(t.Context(), validation.Input{
					Target: f,
				})
				if err != nil || len(errs) != 0 {
					t.Errorf("rule.Integer rejected valid %q: errs=%v err=%v", okVal, errs, err)
				}
			}
		})

		t.Run("huge mantissas are rejected quickly and cannot round-bypass Min or Max", func(t *testing.T) {
			type form struct {
				Amount any             `json:"amount"`
				Price  numeric.Decimal `json:"price"`
				Limit  numeric.Decimal `json:"limit"`
			}
			f := &form{
				Amount: "0." + strings.Repeat("9", 1500),
				Price:  numeric.MustParse("10.00"),
				Limit:  numeric.MustParse("10.000"),
			}
			rules := validation.For(f,
				rule.Field(&f.Amount, rule.Min(1), rule.MultipleOf(1)),
				rule.Field(&f.Price, rule.GTE(&f.Limit), rule.LTE(&f.Limit)),
			)

			start := time.Now()
			errs := mustValidate(t, rules, validation.Input{
				Target: f,
			})
			if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
				t.Fatalf("validation took %v on huge mantissa", elapsed)
			}
			if len(errs.Messages("amount")) != 1 {
				t.Fatalf("expected amount to fail MultipleOf(1), got %v", errs)
			}
			if _, err := numeric.Parse("0." + strings.Repeat("9", 1500)); err == nil {
				t.Fatal("expected numeric.Parse to reject 1500-digit mantissa")
			}
			if len(errs.Messages("price")) != 0 {
				t.Fatalf("expected equal numeric.Decimal comparison to pass, got %v", errs)
			}
		})

		t.Run("Validator panics on nil or non-struct Input.Target", func(t *testing.T) {
			assertPanics := func(t *testing.T, want string, fn func()) {
				t.Helper()
				defer func() {
					r := recover()
					if r == nil {
						t.Fatal("expected panic, got none")
					}
					if !strings.Contains(fmt.Sprint(r), want) {
						t.Fatalf("unexpected panic: %v, want substring %q", r, want)
					}
				}()
				fn()
			}

			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{})
			})
			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				var s []validation.Sometimes[int]
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &s})
			})
			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				var nilStruct *directTargetItem
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: nilStruct})
			})
			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				item := &directTargetItem{}
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &item})
			})
			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: directTargetItem{}})
			})
			assertPanics(t, "Input.Target must be a non-nil pointer to a struct", func() {
				n := 42
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &n})
			})
			assertPanics(t, "can only be used as a direct struct field", func() {
				type badSometimes struct {
					Items []validation.Sometimes[int] `json:"items"`
				}
				_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &badSometimes{}})
			})
		})
	})
}

func TestLiteralComparisonRules(t *testing.T) {
	type form struct {
		Price    int             `json:"price"`
		Discount float64         `json:"discount"`
		Rate     numeric.Decimal `json:"rate"`
		Stock    int             `json:"stock"`
		Score    int             `json:"score"`
		Code     any             `json:"code"`
	}
	var f form
	rules := validation.For(&f,
		rule.Field(&f.Price, rule.GreaterThan(0)),
		rule.Field(&f.Discount, rule.GreaterThanOrEqualTo(0.5)),
		rule.Field(&f.Rate, rule.GreaterThan(0)),
		rule.Field(&f.Stock, rule.LessThan(100)),
		rule.Field(&f.Score, rule.LessThanOrEqualTo(10)),
		rule.Field(&f.Code, rule.GreaterThan(0)),
	)

	tests := []struct {
		name string
		data map[string]any
		want map[string][]string
	}{
		{
			name: "values inside the limits pass",
			data: map[string]any{"price": 1, "discount": 0.5, "rate": "0.00000000000000000001", "stock": 99, "score": 10, "code": "7"},
			want: map[string][]string{},
		},
		{
			name: "values on or past the limits fail",
			data: map[string]any{"price": 0, "discount": 0.49, "rate": "0", "stock": 100, "score": 11},
			want: map[string][]string{
				"price":    {"The price field must be greater than 0."},
				"discount": {"The discount field must be greater than or equal to 0.5."},
				"rate":     {"The rate field must be greater than 0."},
				"stock":    {"The stock field must be less than 100."},
				"score":    {"The score field must be less than or equal to 10."},
			},
		},
		{
			name: "non-numeric values fail",
			data: map[string]any{"code": "abc"},
			want: map[string][]string{
				"code": {"The code field must be greater than 0 characters."},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, validateAs(t, reflect.TypeFor[form](), rules, tt.data)); diff != "" {
				t.Errorf("errors differ (-want +got):\n%s", diff)
			}
		})
	}
}
