package rule

import (
	"context"
	"strings"
	"time"
	_ "time/tzdata" // Timezone works on servers without a zoneinfo database.

	"go.laravel.com/date"
	"go.laravel.com/validation"
)

var (
	// Date requires a valid calendar date with a four-digit year, such as
	// "2026-02-28".
	Date validation.Rule = check{name: "date", passes: func(f validation.Field) bool {
		_, ok := calendar(f.Value)
		return ok
	}}
	// DateTime requires an RFC 3339 timestamp with seconds and a UTC offset,
	// such as "2026-02-28T09:30:00Z", matching how time.Time unmarshals JSON.
	DateTime validation.Rule = check{name: "date", passes: func(f validation.Field) bool {
		_, ok := instant(f.Value)
		return ok
	}}
	// Timezone requires a valid IANA time zone name, such as "America/Chicago".
	// Empty strings and "Local" fail.
	Timezone validation.Rule = check{name: "timezone", passes: func(f validation.Field) bool {
		name, ok := f.Value.(string)
		if !ok || name == "" || name == "Local" {
			return false
		}
		_, err := time.LoadLocation(name)
		return err == nil
	}}

	// AfterToday requires a date strictly after today. Today is determined from
	// [date.Now] in UTC, and timestamps are compared by their UTC calendar date.
	AfterToday validation.Rule = today("after_today", func(order int) bool { return order > 0 })
	// TodayOrAfter requires today's date or a later date.
	TodayOrAfter validation.Rule = today("today_or_after", func(order int) bool { return order >= 0 })
	// BeforeToday requires a date strictly before today.
	BeforeToday validation.Rule = today("before_today", func(order int) bool { return order < 0 })
	// TodayOrBefore requires today's date or an earlier date.
	TodayOrBefore validation.Rule = today("today_or_before", func(order int) bool { return order <= 0 })
)

// DateFormat requires text that matches at least one Go time layout (as used
// by [time.Parse]) exactly. For example, DateFormat("02/01/2006") accepts
// "29/02/2024" and rejects "29/02/2023" and "1/02/2024".
func DateFormat(layouts ...string) validation.Rule {
	return check{
		name: "date_format",
		passes: func(f validation.Field) bool {
			text, ok := f.Value.(string)
			for _, layout := range layouts {
				if t, err := time.Parse(layout, text); ok && err == nil && t.Format(layout) == text {
					return true
				}
			}
			return false
		},
		replace: fixed(map[string]string{"format": strings.Join(layouts, ", ")}),
	}
}

// After requires a date or timestamp strictly after other. Both fields must be
// calendar dates (as accepted by [Date]) or both must be timestamps (as
// accepted by [DateTime]), with timestamps compared by instant.
func After(other string) validation.Rule {
	return dated("after", other, func(order int) bool { return order > 0 })
}

// AfterOrEqual requires a date or timestamp on or after other.
func AfterOrEqual(other string) validation.Rule {
	return dated("after_or_equal", other, func(order int) bool { return order >= 0 })
}

// Before requires a date or timestamp strictly before other.
func Before(other string) validation.Rule {
	return dated("before", other, func(order int) bool { return order < 0 })
}

// BeforeOrEqual requires a date or timestamp on or before other.
func BeforeOrEqual(other string) validation.Rule {
	return dated("before_or_equal", other, func(order int) bool { return order <= 0 })
}

// DateEquals requires the same date or timestamp as other.
func DateEquals(other string) validation.Rule {
	return dated("date_equals", other, func(order int) bool { return order == 0 })
}

// A moment is a field's date or timestamp.
type moment struct {
	t       time.Time
	instant bool
}

func parseMoment(value any) (moment, bool) {
	if t, ok := calendar(value); ok {
		return moment{t: t}, true
	}
	t, ok := instant(value)

	return moment{t: t, instant: true}, ok
}

// dated returns a rule that compares a field's moment with another
// field's. A field that isn't a date or a timestamp fails, with the rule's
// own message, as in Laravel.
func dated(name, other string, passes func(order int) bool) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			value, ok := parseMoment(f.Value)
			limit, otherOK := parseMoment(f.Other(other).Value)
			return ok && otherOK && limit.instant == value.instant && passes(value.t.Compare(limit.t))
		},
		replace: func(f validation.Field) map[string]string {
			label := f.Other(other).Label()
			return map[string]string{"date": label, "other": label}
		},
	}
}

// today returns a rule that compares a field's date with today's.
func today(name string, passes func(order int) bool) validation.Rule {
	return todayComparison{name: name, passes: passes}
}

type todayComparison struct {
	name   string
	passes func(order int) bool
}

func (c todayComparison) Validate(ctx context.Context, f validation.Field) error {
	value, ok := parseMoment(f.Value)
	if !ok {
		return &validation.Failure{Rule: c.name}
	}
	year, month, day := value.t.UTC().Date()
	now := date.Now(ctx).UTC()
	if !value.instant {
		year, month, day = value.t.Date()
	}
	ty, tm, td := now.Date()
	if c.passes(time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Compare(time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC))) {
		return nil
	}

	return &validation.Failure{Rule: c.name}
}

// calendar reads a date such as 2026-02-28, with a year from 0001.
func calendar(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok || len(text) != 10 || text[4] != '-' || text[7] != '-' || text[:4] == "0000" || !digitsAt(text, 0, 4, 5, 7, 8, 10) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.DateOnly, text)

	return t, err == nil
}

// The latest timestamp that every UTC offset can show with a four-digit
// year.
var latestInstant = time.Date(9999, 12, 30, 22, 0, 0, 999999999, time.UTC)

// instant reads an RFC 3339 timestamp with seconds and an offset, such as
// 2026-02-28T09:30:00Z or 2026-02-28T09:30:00.5-05:00.
func instant(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok || len(text) < 20 || text[4] != '-' || text[7] != '-' || text[10] != 'T' && text[10] != 't' || text[13] != ':' || text[16] != ':' ||
		!digitsAt(text, 0, 4, 5, 7, 8, 10, 11, 13, 14, 16, 17, 19) || text[11:13] >= "24" || text[14:16] >= "60" || text[17:19] >= "60" {
		return time.Time{}, false
	}
	end := 19
	if text[end] == '.' {
		start := end + 1
		end = start
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			end++
		}
		if end-start < 1 || end-start > 9 {
			return time.Time{}, false
		}
	}
	switch offset := text[end:]; {
	case offset == "Z" || offset == "z":
	case len(offset) == 6 && (offset[0] == '+' || offset[0] == '-') && offset[3] == ':' && digitsAt(offset, 1, 3, 4, 6) && offset[1:3] < "24" && offset[4:6] < "60":
	default:
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.ToUpper(text))

	return t, err == nil && !t.After(latestInstant)
}

// digitsAt reports whether text holds only ASCII digits in each range of
// bounds, given as start and end pairs.
func digitsAt(text string, bounds ...int) bool {
	for i := 0; i < len(bounds); i += 2 {
		for _, c := range []byte(text[bounds[i]:bounds[i+1]]) {
			if c < '0' || c > '9' {
				return false
			}
		}
	}

	return true
}
