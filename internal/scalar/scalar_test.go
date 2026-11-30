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
