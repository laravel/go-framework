package date

import (
	"context"
	"database/sql/driver"
	"fmt"
	"time"
)

// A Date is a day on the calendar, without a time of day or a location,
// such as an invoice's due date or a user's birthday:
//
//	type Invoice struct {
//		ID    int64     `json:"id"`
//		DueOn date.Date `json:"due_on"`
//	}
//
// It reads and writes a date column, and a nullable column as a *Date. It
// encodes to JSON and text as 2026-10-05, so a request's input and a route
// parameter decode into it. Compare dates with ==, [Date.Before], and
// [Date.After].
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// Of returns the date of t in t's location, so Of(t.In(loc)) is the date
// in loc.
func Of(t time.Time) Date {
	year, month, day := t.Date()

	return Date{year, month, day}
}

// Parse reads a date written as 2026-10-05.
func Parse(s string) (Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return Date{}, fmt.Errorf("date: %q isn't a date written as 2026-10-05", s)
	}

	return Of(t), nil
}

// String returns the date written as 2026-10-05.
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
}

// Format formats the date with a layout, as [time.Time.Format] does, such
// as "January 2, 2006". The layout's time of day reads as midnight.
func (d Date) Format(layout string) string {
	return d.In(time.UTC).Format(layout)
}

// In returns midnight at the start of the date in loc.
func (d Date) In(loc *time.Location) time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, loc)
}

// Weekday returns the day of the week the date falls on.
func (d Date) Weekday() time.Weekday {
	return d.In(time.UTC).Weekday()
}

// AddDays returns the date n days later, or earlier for a negative n.
func (d Date) AddDays(n int) Date {
	return Of(d.In(time.UTC).AddDate(0, 0, n))
}

// AddMonths returns the date months calendar months later, as the package's
// [AddMonths] moves a time, so a month after January 31 is February 28.
func (d Date) AddMonths(months int) Date {
	return Of(AddMonths(d.In(time.UTC), months))
}

// AddYears returns the date years calendar years later, so a year after
// February 29 is February 28.
func (d Date) AddYears(years int) Date {
	return d.AddMonths(12 * years)
}

// DaysUntil returns the days from d to other, negative when other is
// earlier, such as the days left until an invoice is due.
func (d Date) DaysUntil(other Date) int {
	return datesBetween(d.In(time.UTC), other.In(time.UTC))
}

// ForHumans returns how long ago the date was, or how long until it comes,
// counted from [Today], in its largest whole unit: "today", "in 3 days",
// "2 weeks ago", "in 1 month". For a user's day, compare in their location
// with [TodayIn] and [Date.DaysUntil] instead.
func (d Date) ForHumans(ctx context.Context) string {
	return relative(d.In(time.UTC), Today(ctx).In(time.UTC), "today", false)
}

// CompactForHumans returns [Date.ForHumans] with an abbreviated unit, such
// as "in 3d" or "2w ago". It keeps "today" unchanged.
func (d Date) CompactForHumans(ctx context.Context) string {
	return relative(d.In(time.UTC), Today(ctx).In(time.UTC), "today", true)
}

// Before reports whether d is earlier than other.
func (d Date) Before(other Date) bool {
	return d.In(time.UTC).Before(other.In(time.UTC))
}

// After reports whether d is later than other.
func (d Date) After(other Date) bool {
	return other.Before(d)
}

// MarshalText writes the date as 2026-10-05.
func (d Date) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

// UnmarshalText reads a date written as 2026-10-05.
func (d *Date) UnmarshalText(text []byte) error {
	parsed, err := Parse(string(text))
	if err != nil {
		return err
	}
	*d = parsed

	return nil
}

// Value writes the date to a date column.
func (d Date) Value() (driver.Value, error) {
	return d.String(), nil
}

// Scan reads a date column, which a driver gives as a time at midnight or
// as text.
func (d *Date) Scan(src any) error {
	switch src := src.(type) {
	case time.Time:
		*d = Of(src)
		return nil
	case string:
		return d.scanText(src)
	case []byte:
		return d.scanText(string(src))
	case nil:
		return fmt.Errorf("date: the column is NULL, which a date.Date can't hold: declare the field as a *date.Date")
	}

	return fmt.Errorf("date: a date column holds a time or text, but this one holds a %T", src)
}

// scanText reads text that starts with a date, as SQLite stores a date
// that a time.Time wrote, such as 2026-10-05 00:00:00.
func (d *Date) scanText(text string) error {
	if len(text) > len(time.DateOnly) {
		text = text[:len(time.DateOnly)]
	}

	return d.UnmarshalText([]byte(text))
}
