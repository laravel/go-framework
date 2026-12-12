package scalar_test

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.laravel.com/internal/scalar"
)

func TestParseRatBoundsDigitsAndShift(t *testing.T) {
	for _, valid := range []string{
		"0",
		"-0.000",
		"1e1000",
		"1e-1000",
		"1" + strings.Repeat("0", 1000),
		"0." + strings.Repeat("0", 999) + "1",
		strings.Repeat("9", 1000),
		"0." + strings.Repeat("5", 1000),
		strconv.FormatFloat(math.MaxFloat64, 'g', -1, 64),
		strconv.FormatFloat(math.SmallestNonzeroFloat64, 'g', -1, 64),
	} {
		if rat, ok := scalar.ParseRat(valid); !ok || rat == nil {
			t.Errorf("ParseRat(%q) failed, want ok", valid[:min(len(valid), 32)])
		}
	}

	hugeFrac := "0." + strings.Repeat("5", 1_500_000)
	hugeInt := "1" + strings.Repeat("0", 1_500_000)
	hugeZeroFrac := "0." + strings.Repeat("0", 1_500_000) + "1"

	for _, bad := range []string{
		hugeFrac,
		hugeInt,
		hugeZeroFrac,
		strings.Repeat("5", 1001),
		"0." + strings.Repeat("5", 1001),
		"1" + strings.Repeat("0", 1001),
		"1.5e-1000",
		"1e1001",
		"1e-1001",
		"1/2",
		"1_000",
		"0x1p10",
	} {
		start := time.Now()
		if rat, ok := scalar.ParseRat(bad); ok || rat != nil {
			t.Errorf("ParseRat(%q...) succeeded, want false", bad[:min(len(bad), 32)])
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Errorf("ParseRat(%q...) took %v, want fast rejection", bad[:min(len(bad), 32)], elapsed)
		}
	}
}

func TestParseNumberBool(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
		ok   bool
	}{
		{"0e-99999999999999999999", false, true},
		{"-0.0000e99999999999999999999", false, true},
		{"1" + strings.Repeat("0", 1001) + "e-1001", true, true},
		{"0." + strings.Repeat("0", 1000) + "1e1001", true, true},
		{"1e-99999999999999999999", false, false},
		{"-1.0", false, false},
		{"0e", false, false},
		{"1/1", false, false},
	} {
		if got, ok := scalar.ParseNumberBool(tc.text); got != tc.want || ok != tc.ok {
			t.Errorf("ParseNumberBool(%.24q) = (%v, %v), want (%v, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseIntAndParseUintExactBounds(t *testing.T) {
	// Boundary floats without numberText: 2^63 overflows int64; -2^63 is exact MinInt64; 2^64 overflows uint64.
	if v, ok := scalar.ParseInt(float64(1<<63), ""); ok {
		t.Errorf("ParseInt(float64(1<<63)) = %d, want false", v)
	}
	if v, ok := scalar.ParseInt(-float64(1<<63), ""); !ok || v != math.MinInt64 {
		t.Errorf("ParseInt(-float64(1<<63)) = (%d, %v), want (%d, true)", v, ok, int64(math.MinInt64))
	}
	if v, ok := scalar.ParseInt(float64(-9223372036854775808), "-9223372036854776000"); ok {
		t.Errorf("ParseInt(-9223372036854776000 via numberText) = %d, want false", v)
	}
	if v, ok := scalar.ParseInt(uint64(9223372036854776000), ""); ok {
		t.Errorf("ParseInt(uint64(9223372036854776000)) = %d, want false", v)
	}

	if v, neg, ok := scalar.ParseUint(float64(uint64(1)<<63)*2, ""); ok || neg {
		t.Errorf("ParseUint(float64(1<<64)) = (%d, %v, %v), want (0, false, false)", v, neg, ok)
	}
	if v, neg, ok := scalar.ParseUint(uint64(9223372036854776000), ""); !ok || neg || v != 9223372036854776000 {
		t.Errorf("ParseUint(uint64(9223372036854776000)) = (%d, %v, %v), want exact", v, neg, ok)
	}
	if v, neg, ok := scalar.ParseUint(uint64(18446744073709550000), ""); !ok || neg || v != 18446744073709550000 {
		t.Errorf("ParseUint(uint64(18446744073709550000)) = (%d, %v, %v), want exact", v, neg, ok)
	}
	if v, neg, ok := scalar.ParseUint(float64(18446744073709551616), "18446744073709551616"); ok || neg {
		t.Errorf("ParseUint(18446744073709551616 via numberText) = (%d, %v, %v), want (0, false, false)", v, neg, ok)
	}
	if v, neg, ok := scalar.ParseUint(float64(-9223372036854775808), "-9223372036854776000"); ok || !neg {
		t.Errorf("ParseUint(-9223372036854776000 via numberText) = (%d, %v, %v), want (0, true, false)", v, neg, ok)
	}
}

func TestParseBoolIntUintSupportAllGoIntegerTypesAndFloat32(t *testing.T) {
	for _, truthy := range []any{
		int(1), int8(1), int16(1), int32(1), int64(1),
		uint(1), uint8(1), uint16(1), uint32(1), uint64(1),
		float32(1), float64(1),
	} {
		if b, ok := scalar.ParseBool(truthy); !ok || !b {
			t.Errorf("ParseBool(%T(%v)) = (%v, %v), want (true, true)", truthy, truthy, b, ok)
		}
	}
	for _, falsy := range []any{
		int(0), int8(0), int16(0), int32(0), int64(0),
		uint(0), uint8(0), uint16(0), uint32(0), uint64(0),
		float32(0), float64(0),
	} {
		if b, ok := scalar.ParseBool(falsy); !ok || b {
			t.Errorf("ParseBool(%T(%v)) = (%v, %v), want (false, true)", falsy, falsy, b, ok)
		}
	}
	for _, badBool := range []any{int(2), int8(-1), uint16(2), float32(1.5), float32(math.NaN())} {
		if b, ok := scalar.ParseBool(badBool); ok {
			t.Errorf("ParseBool(%T(%v)) = (%v, true), want false", badBool, badBool, b)
		}
	}

	for _, tc := range []struct {
		in   any
		want int64
	}{
		{int(-7), -7},
		{int8(-8), -8},
		{int16(-16), -16},
		{int32(-32), -32},
		{uint(7), 7},
		{uint8(8), 8},
		{uint16(16), 16},
		{uint32(32), 32},
		{float32(42), 42},
		{float32(-1 << 63), math.MinInt64},
	} {
		if got, ok := scalar.ParseInt(tc.in, ""); !ok || got != tc.want {
			t.Errorf("ParseInt(%T(%v)) = (%d, %v), want (%d, true)", tc.in, tc.in, got, ok, tc.want)
		}
	}
	for _, badInt := range []any{float32(1.5), float32(math.NaN()), float32(math.Inf(1)), float32(1 << 63)} {
		if got, ok := scalar.ParseInt(badInt, ""); ok {
			t.Errorf("ParseInt(%T(%v)) = (%d, true), want false", badInt, badInt, got)
		}
	}

	for _, tc := range []struct {
		in   any
		want uint64
	}{
		{int(7), 7},
		{int8(8), 8},
		{int16(16), 16},
		{int32(32), 32},
		{uint(7), 7},
		{uint8(8), 8},
		{uint16(16), 16},
		{uint32(32), 32},
		{float32(42), 42},
	} {
		if got, neg, ok := scalar.ParseUint(tc.in, ""); !ok || neg || got != tc.want {
			t.Errorf("ParseUint(%T(%v)) = (%d, %v, %v), want (%d, false, true)", tc.in, tc.in, got, neg, ok, tc.want)
		}
	}
	for _, negIn := range []any{int(-1), int8(-2), int16(-3), int32(-4), float32(-5)} {
		if got, neg, ok := scalar.ParseUint(negIn, ""); ok || !neg {
			t.Errorf("ParseUint(%T(%v)) = (%d, %v, %v), want (0, true, false)", negIn, negIn, got, neg, ok)
		}
	}
	for _, badUint := range []any{float32(1.5), float32(math.NaN()), float32(math.Inf(1)), float32(float64(uint64(1)<<63) * 2)} {
		if got, neg, ok := scalar.ParseUint(badUint, ""); ok || neg {
			t.Errorf("ParseUint(%T(%v)) = (%d, %v, %v), want (0, false, false)", badUint, badUint, got, neg, ok)
		}
	}
}
