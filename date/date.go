// Package date answers calendar questions about times, and describes them
// for people to read.
//
//	date.ForHumans(ctx, post.CreatedAt)          // 3 minutes ago, or in 2 hours
//	date.DurationForHumans(incident.Duration())  // 4 minutes
//	date.IsPast(ctx, trialEndsAt)                // true once the trial is over
//	date.IsWeekend(order.PlacedAt)               // true on a Saturday or a Sunday
//	date.StartOfDay(t), date.EndOfDay(t)         // the day's first and last moments
//	date.DiffInDays(user.CreatedAt, trialEndsAt) // 30
//
// A [Date] is a day on the calendar without a time, such as a due date,
// and [TodayIn] returns today's date in a user's location.
//
// The functions that compare a time with now take a context, and read the
// application's clock from it. Calendar questions, such as which day a time
// is on, are answered in the time's own location.
//
// To format a time, use its Format method with a layout, as in
// post.CreatedAt.Format("January 2, 2006"). For arithmetic, use its Add
// and AddDate methods, or [AddMonths] and [AddYears] for months and years
// that stop at the end of a shorter month.
package date

import (
	"context"
	"fmt"
	"time"
)

// ForHumans returns how long ago a time was, or how long until it comes,
// measured from now, in its largest whole unit: "just now", "3 minutes
// ago", "in 2 hours", "1 year ago". Days, weeks, months, and years follow
// the calendar in t's location, as [DiffInDays] and [DiffInMonths] count
// them, so 30 days from October 5 is "in 4 weeks", and February 1 to
// March 1 is a month.
func ForHumans(ctx context.Context, t time.Time) string {
	return relative(t, Now(ctx).In(t.Location()), "just now", false)
}

// CompactForHumans returns [ForHumans] with an abbreviated unit, such as
// "4m ago" or "in 2h". It keeps "just now" unchanged.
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

// DurationForHumans describes a length of time in its largest whole unit:
// "less than a second", "45 seconds", "4 minutes", "1 hour", "2 weeks".
// A negative duration reads as its length.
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
			return int64(d / u.size), u.name
		}
	}

	return int64(d / time.Second), "second"
}
