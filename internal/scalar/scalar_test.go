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
