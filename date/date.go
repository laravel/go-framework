// Package date provides calendar helpers, human-readable relative time
// formatting, an application-scoped clock, and a calendar [Date] type without a
// time of day.
//
// Use [ForHumans], [DurationForHumans], [IsPast], [IsWeekend], [StartOfDay],
// [EndOfDay], and [DiffInDays] to inspect and describe [time.Time] values:
//
//	date.ForHumans(ctx, post.CreatedAt)          // "3 minutes ago" or "in 2 hours"
//	date.DurationForHumans(incident.Duration())  // "4 minutes"
//	date.IsPast(ctx, trialEndsAt)                // true once the trial is over
//	date.IsWeekend(order.PlacedAt)               // true on a Saturday or Sunday
//	date.StartOfDay(t), date.EndOfDay(t)         // the day's first and last instants
//	date.DiffInDays(user.CreatedAt, trialEndsAt) // 30
//
// Represent a calendar date without a time of day, such as a due date or
// birthday, with [Date]. Call [Now], [Today], or [TodayIn] to read the current
// time from the application clock carried in ctx.
//
// Functions that compare a time against the current instant take a
// [context.Context] and read the application's clock from it. Calendar
// operations evaluate dates in the time's own [time.Location].
//
// For custom string formatting, call [time.Time.Format] with a Go layout such
// as "January 2, 2006". For duration arithmetic, call [time.Time.Add] or
// [time.Time.AddDate], or use [AddMonths] and [AddYears] to clamp overflowing
// days to the end of shorter months.
package date

import (
	"context"
	"fmt"
	"time"
)

// ForHumans describes how far in the past or future t is relative to [Now],
// expressed in the largest whole unit, such as "just now", "3 minutes ago",
// "in 2 hours", or "1 year ago".
//
// Days, weeks, months, and years follow the calendar in t's location, matching
// [DiffInDays] and [DiffInMonths]. For example, 30 days from October 5 returns
// "in 4 weeks", and February 1 to March 1 counts as 1 month. ForHumans panics
// if ctx does not carry an application scope.
func ForHumans(ctx context.Context, t time.Time) string {
	return relative(t, Now(ctx).In(t.Location()), "just now", false)
}

// CompactForHumans formats the relative time like [ForHumans] using abbreviated
// unit suffixes such as "4m ago" or "in 2h". Values under one second still
// return "just now". CompactForHumans panics if ctx does not carry an
// application scope.
func CompactForHumans(ctx context.Context, t time.Time) string {
	return relative(t, Now(ctx).In(t.Location()), "just now", true)
}

func relative(t, now time.Time, same string, compact bool) string {
	earlier, later := t, now
	future := earlier.After(later)
	if future {
		earlier, later = later, earlier
	}

	amount, unit, short := calendarUnit(earlier, later)
	if amount == 0 {
		return same
	}
	if compact {
		unit = short
	} else {
		unit = " " + unit
		if amount != 1 {
			unit += "s"
		}
	}

	if future {
		return fmt.Sprintf("in %d%s", amount, unit)
	}

	return fmt.Sprintf("%d%s ago", amount, unit)
}

// calendarUnit returns the count in the largest whole calendar unit, its name,
// and its abbreviation. The count is zero when the difference is under a second.
func calendarUnit(earlier, later time.Time) (int, string, string) {
	if months := DiffInMonths(earlier, later); months >= 12 {
		return months / 12, "year", "y"
	} else if months > 0 {
		return months, "month", "mo"
	}
	if days := DiffInDays(earlier, later); days >= 7 {
		return days / 7, "week", "w"
	} else if days > 0 {
		return days, "day", "d"
	}

	d := later.Sub(earlier)
	switch {
	case d >= time.Hour:
		return int(d / time.Hour), "hour", "h"
	case d >= time.Minute:
		return int(d / time.Minute), "minute", "m"
	}

	return int(d / time.Second), "second", "s"
}

// DurationForHumans formats a [time.Duration] in its largest whole unit, such
// as "less than a second", "45 seconds", "4 minutes", "1 hour", or "2 weeks".
// Negative durations are formatted using their absolute length.
func DurationForHumans(d time.Duration) string {
	d = d.Abs()
	if d < time.Second {
		return "less than a second"
	}

	amount, unit := largestUnit(d)
	if amount != 1 {
		unit += "s"
	}

	return fmt.Sprintf("%d %s", amount, unit)
}

func largestUnit(d time.Duration) (int64, string) {
	const day = 24 * time.Hour
	for _, u := range []struct {
		size time.Duration
		name string
	}{
		{365 * day, "year"}, {30 * day, "month"}, {7 * day, "week"}, {day, "day"},
		{time.Hour, "hour"}, {time.Minute, "minute"},
	} {
		if d >= u.size {
			n := int64(d / u.size)
			if u.name == "month" {
				// 360 to 364 days are 12 thirty-day months, but less than a year.
				n = min(n, 11)
			}

			return n, u.name
		}
	}

	return int64(d / time.Second), "second"
}
