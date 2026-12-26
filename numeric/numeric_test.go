package numeric_test

import (
	"encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/numeric"
)

func TestParseKeepsDigitsAsWritten(t *testing.T) {
	cases := map[string]string{
		"19.90":   "19.90",
		"-0.05":   "-0.05",
		"+7":      "7",
		".5":      "0.5",
		"5.":      "5",
		"1.5e3":   "1500",
		"1.5E-3":  "0.0015",
		"-12e-1":  "-1.2",
		"0000.10": "0.10",
	}
	for input, want := range cases {
		d, err := numeric.Parse(input)
		if err != nil || d.String() != want {
			t.Errorf("Parse(%q) = %s (%v), want %s", input, d, err, want)
		}
	}

	for _, input := range []string{"", ".", "-", "1.2.3", "1,5", " 1", "1e", "1e1001", "0x10", "NaN", "1_000"} {
		if d, err := numeric.Parse(input); err == nil {
			t.Errorf("Parse(%q) = %s, want an error", input, d)
		}
	}
}

func TestParseBoundsHugeMantissaAndScale(t *testing.T) {
	// Boundary exponents still parse and round-trip through String.
	for _, valid := range []string{"1e1000", "1e-1000", strings.Repeat("9", 1000), "0." + strings.Repeat("5", 1000)} {
		d, err := numeric.Parse(valid)
		if err != nil {
			t.Fatalf("Parse(%q...) failed: %v", valid[:min(len(valid), 32)], err)
		}
		roundTrip, err := numeric.Parse(d.String())
		if err != nil || !roundTrip.Equal(d) {
			t.Fatalf("round-trip Parse(d.String()) failed for %q...: %v", valid[:min(len(valid), 32)], err)
		}
	}

	for _, bad := range []string{
		"0." + strings.Repeat("5", 1_500_000),
		"0." + strings.Repeat("0", 1_500_000),
		"1" + strings.Repeat("0", 1_500_000),
		strings.Repeat("5", 1001),
		"0." + strings.Repeat("5", 1001),
		"1.5e-1000",
		"1" + strings.Repeat("0", 999) + "e1000",
	} {
		start := time.Now()
		if _, err := numeric.Parse(bad); err == nil {
			t.Errorf("Parse(%q...) succeeded, want error", bad[:min(len(bad), 32)])
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Errorf("Parse(%q...) took %v, want fast rejection", bad[:min(len(bad), 32)], elapsed)
		}
	}
}

func TestArithmeticIsExact(t *testing.T) {
	d := numeric.MustParse
	cases := []struct {
		name string
		got  numeric.Decimal
		want string
	}{
		{"add keeps the larger scale", d("19.99").Add(d("0.01")), "20.00"},
		{"float rounding doesn't happen", d("0.1").Add(d("0.2")), "0.3"},
		{"sub below zero", d("1.5").Sub(d("2.75")), "-1.25"},
		{"mul adds scales", d("19.99").Mul(numeric.FromInt(3)), "59.97"},
		{"mul of fractions", d("-0.5").Mul(d("0.25")), "-0.125"},
		{"div rounds half up", numeric.FromInt(2).Div(numeric.FromInt(3), 2), "0.67"},
		{"div rounds down", numeric.FromInt(1).Div(numeric.FromInt(3), 2), "0.33"},
		{"div rounds half away from zero when negative", numeric.FromInt(-2).Div(numeric.FromInt(3), 2), "-0.67"},
		{"div by a fraction", d("10.5").Div(d("0.25"), 2), "42.00"},
		{"div with a divisor of larger scale than places", d("1").Div(d("0.0003"), 0), "3333"},
		{"div of an exact half", d("0.125").Div(numeric.FromInt(1), 2), "0.13"},
		{"round half away from zero", d("1.005").Round(2), "1.01"},
		{"round a negative half", d("-1.005").Round(2), "-1.01"},
		{"round below half", d("1.004").Round(2), "1.00"},
		{"round pads", d("1.5").Round(2), "1.50"},
		{"round to a whole", d("2.5").Round(0), "3"},
		{"cents", numeric.New(1999, 2), "19.99"},
		{"small cents", numeric.New(-5, 2), "-0.05"},
		{"neg", d("3.10").Neg(), "-3.10"},
		{"abs", d("-3.10").Abs(), "3.10"},
		{"zero value", numeric.Decimal{}, "0"},
		{"zero value adds", numeric.Decimal{}.Add(d("1.20")), "1.20"},
	}
	for _, c := range cases {
		if c.got.String() != c.want {
			t.Errorf("%s: got %s, want %s", c.name, c.got, c.want)
		}
	}
}

func TestDecimalIsNotComparable(t *testing.T) {
	if reflect.TypeFor[numeric.Decimal]().Comparable() {
		t.Error("== must not compare decimals by pointer")
	}
}

func TestComparisonIgnoresScale(t *testing.T) {
	d := numeric.MustParse
	if !d("1.5").Equal(d("1.50")) || d("1.5").Cmp(d("1.50")) != 0 {
		t.Error("1.5 and 1.50 differ, want them equal")
	}
	if d("-2").Cmp(d("1.99")) != -1 || d("10").Cmp(d("9.999")) != 1 {
		t.Error("Cmp orders numbers wrongly")
	}
	if !(numeric.Decimal{}).Equal(d("0.00")) || !d("0.00").IsZero() || d("-0.01").Sign() != -1 {
		t.Error("zero isn't zero at every scale")
	}
	if got := d("19.99").Float64(); got != 19.99 {
		t.Errorf("Float64 = %v, want 19.99", got)
	}
}

func TestDivisionByZeroPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Div by zero returned, want a panic")
		}
	}()
	numeric.FromInt(1).Div(numeric.MustParse("0.00"), 2)
}

func TestJSONIsAStringAndReadsNumbersToo(t *testing.T) {
	type order struct {
		Total numeric.Decimal  `json:"total"`
		Tip   *numeric.Decimal `json:"tip"`
	}

	encoded, err := json.Marshal(order{Total: numeric.MustParse("149.90")})
	if err != nil || string(encoded) != `{"total":"149.90","tip":null}` {
		t.Errorf("Marshal = %s (%v)", encoded, err)
	}

	var got order
	if err := json.Unmarshal([]byte(`{"total": 12345678901234567890.123456789, "tip": "2.50"}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total.String() != "12345678901234567890.123456789" || got.Tip == nil || got.Tip.String() != "2.50" {
		t.Errorf("Unmarshal = %s and %v, want every digit", got.Total, got.Tip)
	}

	if err := json.Unmarshal([]byte(`{"total": "12abc"}`), &got); err == nil {
		t.Error("a total of 12abc decoded, want an error")
	}
	if err := json.Unmarshal([]byte(`{"total": true}`), &got); err == nil {
		t.Error("a total of true decoded, want an error")
	}
}

func TestScanReadsWhatEachDriverReturns(t *testing.T) {
	cases := []struct {
		src  any
		want string
	}{
		{"149.990", "149.990"},
		{[]byte("-0.10"), "-0.10"},
		{int64(42), "42"},
		{0.1, "0.1"},
		{149.99, "149.99"},
	}
	for _, c := range cases {
		var d numeric.Decimal
		if err := d.Scan(c.src); err != nil || d.String() != c.want {
			t.Errorf("Scan(%#v) = %s (%v), want %s", c.src, d, err, c.want)
		}
	}

	var d numeric.Decimal
	if err := d.Scan(nil); err == nil {
		t.Error("Scan(nil) succeeded, want an error that names *numeric.Decimal")
	}
	if v, err := numeric.MustParse("19.90").Value(); err != nil || v != "19.90" {
		t.Errorf("Value = %v (%v), want 19.90", v, err)
	}
}

func TestGoSyntaxShowsTheNumber(t *testing.T) {
	line := struct {
		Amount numeric.Decimal
		Tip    *numeric.Decimal
	}{Amount: numeric.MustParse("32.50")}

	got := fmt.Sprintf("%#v", line)
	if want := `struct { Amount numeric.Decimal; Tip *numeric.Decimal }{Amount:numeric.MustParse("32.50"), Tip:<nil>}`; got != want {
		t.Errorf("%%#v is %s, want %s", got, want)
	}
}
