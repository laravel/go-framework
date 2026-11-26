package schedule

import (
	"testing"
	"time"
)

func at(text string) time.Time {
	t, err := time.Parse("2006-01-02 15:04 MST", text)
	if err != nil {
		panic(err)
	}

	return t
}

func TestExpressionsMatchTheirMinutes(t *testing.T) {
	tests := []struct {
		expression string
		time       string
		want       bool
	}{
		{"*/15 * * * *", "2026-10-05 13:45 UTC", true},
		{"*/15 * * * *", "2026-10-05 13:46 UTC", false},
		{"5-20/5 * * * *", "2026-10-05 13:20 UTC", true},
		{"5-20/5 * * * *", "2026-10-05 13:25 UTC", false},
		{"10/20 * * * *", "2026-10-05 13:50 UTC", true},
		{"10/20 * * * *", "2026-10-05 13:00 UTC", false},
		{"0 8-17 * * MON-FRI", "2026-10-09 17:00 UTC", true}, // a Friday
		{"0 8-17 * * MON-FRI", "2026-10-10 12:00 UTC", false},
		{"0 0 * JAN,jul *", "2026-07-01 00:00 UTC", true},
		{"0 0 * * 7", "2026-10-04 00:00 UTC", true}, // a Sunday
		{"0 0 * * 0", "2026-10-04 00:00 UTC", true},
		// Both day fields restricted: either one matches.
		{"0 0 1 * MON", "2026-10-05 00:00 UTC", true},
		{"0 0 1 * MON", "2026-10-01 00:00 UTC", true}, // a Thursday
		{"0 0 1 * MON", "2026-10-06 00:00 UTC", false},
		// One day field restricted: both must match.
		{"0 0 * * MON", "2026-10-01 00:00 UTC", false},
		{"0 15 L * *", "2026-02-28 15:00 UTC", true},
		{"0 15 L * *", "2028-02-28 15:00 UTC", false}, // a leap year
		{"0 15 L * *", "2028-02-29 15:00 UTC", true},
		{"0 15 1,L * *", "2026-03-01 15:00 UTC", true},
	}
	for _, test := range tests {
		e, err := parseExpression(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		if got := e.matches(at(test.time)); got != test.want {
			t.Errorf("%s matched %s: %t, want %t", test.expression, test.time, got, test.want)
		}
	}
}

func TestExpressionsFindTheirNextMinute(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		expression string
		after      string
		location   *time.Location
		want       string
	}{
		{"* * * * *", "2026-10-05 13:45 UTC", time.UTC, "2026-10-05 13:46 UTC"},
		{"30 2 * * *", "2026-10-05 13:45 UTC", time.UTC, "2026-10-06 02:30 UTC"},
		{"0 0 1 1 *", "2026-10-05 13:45 UTC", time.UTC, "2027-01-01 00:00 UTC"},
		{"0 15 L * *", "2026-02-10 00:00 UTC", time.UTC, "2026-02-28 15:00 UTC"},
		{"0 0 29 2 *", "2026-03-01 00:00 UTC", time.UTC, "2028-02-29 00:00 UTC"},
		{"0 8 * * *", "2026-10-05 13:45 UTC", chicago, "2026-10-06 13:00 UTC"}, // CDT
		{"0 8 * * *", "2026-12-05 13:45 UTC", chicago, "2026-12-05 14:00 UTC"}, // CST
		{"30 1 * * *", "2026-11-01 07:15 UTC", chicago, "2026-11-01 07:30 UTC"},
		// 02:30 doesn't exist on the day clocks spring forward.
		{"30 2 * * *", "2027-03-14 00:00 CST", chicago, "2027-03-15 07:30 UTC"},
	}
	for _, test := range tests {
		e, err := parseExpression(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		after := at(test.after)
		if test.location == chicago && after.Location() != time.UTC {
			after, _ = time.ParseInLocation("2006-01-02 15:04 MST", test.after, chicago)
		}
		got, ok := e.next(after, test.location)
		if !ok || !got.Equal(at(test.want)) {
			t.Errorf("%s after %s in %s: %s, %t, want %s", test.expression, test.after, test.location, got.UTC(), ok, test.want)
		}
	}

	february30, _ := parseExpression("0 0 30 2 *")
	if got, ok := february30.next(at("2026-01-01 00:00 UTC"), time.UTC); ok {
		t.Errorf("February 30 ran next at %s", got)
	}
}

func TestExpressionsThatArentValid(t *testing.T) {
	for _, expression := range []string{"* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "20-10 * * * *", "* * * FOO *"} {
		if _, err := parseExpression(expression); err == nil {
			t.Errorf("%q parsed", expression)
		}
	}
}
