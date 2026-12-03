package carbon

import (
	stdtime "time"

	"github.com/dromara/carbon/v2"
)

type Carbon = carbon.Carbon

// New returns a new Carbon object.
func New(time ...stdtime.Time) *Carbon {
	return carbon.NewCarbon(time...)
}

// ZeroValue returns the zero value of Carbon object.
func ZeroValue() *Carbon {
	return carbon.ZeroValue()
}

// EpochValue returns the unix epoch value of Carbon object.
func EpochValue() *Carbon {
	return carbon.EpochValue()
}

// DefaultTimezone gets the default timezone.
func DefaultTimezone() string {
	return carbon.DefaultTimezone
}

// SetTimezone sets timezone.
func SetTimezone(timezone string) *Carbon {
	return carbon.SetTimezone(timezone)
}

// SetLocale sets language locale.
func SetLocale(locale string) *Carbon {
	return carbon.SetLocale(locale)
}

// SetTestNow sets the test time, remember to clean after use.
func SetTestNow(c *Carbon) {
	carbon.SetTestNow(c)
}

// ClearTestNow clears the test time.
func ClearTestNow() {
	carbon.ClearTestNow()
}

// IsTestNow determines if the test now time is set.
func IsTestNow() bool {
	return carbon.IsTestNow()
}

// Now returns a Carbon object of now.
func Now(timezone ...string) *Carbon {
	return carbon.Now(timezone...)
}

// Parse returns a Carbon object of given value.
func Parse(value string, timezone ...string) *Carbon {
	return carbon.Parse(value, timezone...)
}

// ParseByLayout returns a Carbon object by a confirmed layout.
func ParseByLayout[T string | []string](value string, layout T, timezone ...string) (c *Carbon) {
	switch v := any(layout).(type) {
	case string:
		c = carbon.ParseByLayout(value, v, timezone...)
	case []string:
		c = carbon.ParseByLayouts(value, v, timezone...)
	}
	return
}

// ParseByFormat returns a Carbon object by a confirmed format.
func ParseByFormat[T string | []string](value string, format T, timezone ...string) (c *Carbon) {
	switch v := any(format).(type) {
	case string:
		c = carbon.ParseByFormat(value, v, timezone...)
	case []string:
		c = carbon.ParseByFormats(value, v, timezone...)
	}
	return
}

// FromTimestamp returns a Carbon object of given timestamp.
func FromTimestamp(timestamp int64, timezone ...string) *Carbon {
	return carbon.CreateFromTimestamp(timestamp, timezone...)
}

// FromTimestampMilli returns a Carbon object of given millisecond timestamp.
func FromTimestampMilli(timestamp int64, timezone ...string) *Carbon {
	return carbon.CreateFromTimestampMilli(timestamp, timezone...)
}

// FromTimestampMicro returns a Carbon object of given microsecond timestamp.
func FromTimestampMicro(timestamp int64, timezone ...string) *Carbon {
	return carbon.CreateFromTimestampMicro(timestamp, timezone...)
}

// FromTimestampNano returns a Carbon object of given nanosecond timestamp.
func FromTimestampNano(timestamp int64, timezone ...string) *Carbon {
	return carbon.CreateFromTimestampNano(timestamp, timezone...)
}

// FromDateTime returns a Carbon object of given date and time.
func FromDateTime(year int, month int, day int, hour int, minute int, second int, timezone ...string) *Carbon {
	return carbon.CreateFromDateTime(year, month, day, hour, minute, second, timezone...)
}

// FromDateTimeMilli returns a Carbon object of given date and millisecond time.
func FromDateTimeMilli(year int, month int, day int, hour int, minute int, second int, millisecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateTimeMilli(year, month, day, hour, minute, second, millisecond, timezone...)
}

// FromDateTimeMicro returns a Carbon object of given date and microsecond time.
func FromDateTimeMicro(year int, month int, day int, hour int, minute int, second int, microsecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateTimeMicro(year, month, day, hour, minute, second, microsecond, timezone...)
}

// FromDateTimeNano returns a Carbon object of given date and nanosecond time.
func FromDateTimeNano(year int, month int, day int, hour int, minute int, second int, nanosecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateTimeNano(year, month, day, hour, minute, second, nanosecond, timezone...)
}

// FromDate returns a Carbon object of given date.
func FromDate(year int, month int, day int, timezone ...string) *Carbon {
	return carbon.CreateFromDate(year, month, day, timezone...)
}

// FromDateMilli returns a Carbon object of given millisecond date.
func FromDateMilli(year int, month int, day int, millisecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateMilli(year, month, day, millisecond, timezone...)
}

// FromDateMicro returns a Carbon object of given microsecond date.
func FromDateMicro(year int, month int, day int, microsecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateMicro(year, month, day, microsecond, timezone...)
}

// FromDateNano returns a Carbon object of given nanosecond date.
func FromDateNano(year int, month int, day int, nanosecond int, timezone ...string) *Carbon {
	return carbon.CreateFromDateNano(year, month, day, nanosecond, timezone...)
}

// FromTime returns a Carbon object of given time.
func FromTime(hour int, minute int, second int, timezone ...string) *Carbon {
	return carbon.CreateFromTime(hour, minute, second, timezone...)
}

// FromTimeMilli returns a Carbon object of given millisecond time.
func FromTimeMilli(hour int, minute int, second int, millisecond int, timezone ...string) *Carbon {
	return carbon.CreateFromTimeMilli(hour, minute, second, millisecond, timezone...)
}

// FromTimeMicro returns a Carbon object of given microsecond time.
func FromTimeMicro(hour int, minute int, second int, microsecond int, timezone ...string) *Carbon {
	return carbon.CreateFromTimeMicro(hour, minute, second, microsecond, timezone...)
}

// FromTimeNano returns a Carbon object of given nanosecond time.
func FromTimeNano(hour int, minute int, second int, nanosecond int, timezone ...string) *Carbon {
	return carbon.CreateFromTimeNano(hour, minute, second, nanosecond, timezone...)
}

// FromStdTime returns a Carbon object of given time.Time object.
func FromStdTime(time stdtime.Time, timezone ...string) *Carbon {
	return carbon.CreateFromStdTime(time, timezone...)
}

// FromLunar returns a Carbon object from Lunar date.
func FromLunar(year, month, day int, isLeapMonth bool) *Carbon {
	return carbon.CreateFromLunar(year, month, day, isLeapMonth)
}

// FromJulian returns a Carbon object from Julian Day or Modified Julian Day.
func FromJulian(f float64) *Carbon {
	return carbon.CreateFromJulian(f)
}

// FromPersian returns a Carbon object from Persian date.
func FromPersian(year, month, day int) *Carbon {
	return carbon.CreateFromPersian(year, month, day)
}

// FromHebrew returns a Carbon object from Hebrew date.
func FromHebrew(year, month, day int) *Carbon {
	return carbon.CreateFromHebrew(year, month, day)
}

const (
	AtomLayout             = carbon.AtomLayout
	Bangalore              = carbon.Bangalore
	EpochYear              = carbon.EpochYear
	FormattedDateLayout    = carbon.FormattedDateLayout
	FormattedDayDateLayout = carbon.FormattedDayDateLayout
	Hanoi                  = carbon.Hanoi
	HoChiMinh              = carbon.HoChiMinh
	HttpFormat             = carbon.HttpFormat
	HttpLayout             = carbon.HttpLayout
	ISO8601ZuluLayout      = carbon.ISO8601ZuluLayout
	ISO8601ZuluMicroLayout = carbon.ISO8601ZuluMicroLayout
	ISO8601ZuluMilliLayout = carbon.ISO8601ZuluMilliLayout
	ISO8601ZuluNanoLayout  = carbon.ISO8601ZuluNanoLayout
	Jakarta                = carbon.Jakarta
	Kolkata                = carbon.Kolkata
	MET                    = carbon.MET
	MaxDay                 = carbon.MaxDay
	MaxHour                = carbon.MaxHour
	MaxMinute              = carbon.MaxMinute
	MaxMonth               = carbon.MaxMonth
	MaxNanosecond          = carbon.MaxNanosecond
	MaxSecond              = carbon.MaxSecond
	MaxYear                = carbon.MaxYear
	MexicoCity             = carbon.MexicoCity
	MinDay                 = carbon.MinDay
	MinHour                = carbon.MinHour
	MinMinute              = carbon.MinMinute
	MinMonth               = carbon.MinMonth
	MinNanosecond          = carbon.MinNanosecond
	MinSecond              = carbon.MinSecond
	MinYear                = carbon.MinYear
	Mumbai                 = carbon.Mumbai
	PrecisionMicrosecond   = carbon.PrecisionMicrosecond
	PrecisionMillisecond   = carbon.PrecisionMillisecond
	PrecisionNanosecond    = carbon.PrecisionNanosecond
	PrecisionSecond        = carbon.PrecisionSecond
	Pyongyang              = carbon.Pyongyang
	Qatar                  = carbon.Qatar
	SaoPaulo               = carbon.SaoPaulo
	TimestampLayout        = carbon.TimestampLayout
	TimestampMicroLayout   = carbon.TimestampMicroLayout
	TimestampMilliLayout   = carbon.TimestampMilliLayout
	TimestampNanoLayout    = carbon.TimestampNanoLayout
	UCT                    = carbon.UCT
	Version                = carbon.Version
	W3cFormat              = carbon.W3cFormat
	W3cLayout              = carbon.W3cLayout
	Zulu                   = carbon.Zulu
)

type (
	Default                         = carbon.Default
	Duration                        = carbon.Duration
	StdTime                         = carbon.StdTime
	Location                        = carbon.Location
	Weekday                         = carbon.Weekday
	Language                        = carbon.Language
	FrozenNow                       = carbon.FrozenNow
	LayoutTyper                     = carbon.LayoutTyper
	FormatTyper                     = carbon.FormatTyper
	TimestampTyper                  = carbon.TimestampTyper
	LayoutType[T LayoutTyper]       = carbon.LayoutType[T]
	FormatType[T FormatTyper]       = carbon.FormatType[T]
	TimestampType[T TimestampTyper] = carbon.TimestampType[T]
)

func CreateFromTimestamp(timestamp int64, timezone ...string) *Carbon {
	return FromTimestamp(timestamp, timezone...)
}
func CreateFromTimestampMilli(timestamp int64, timezone ...string) *Carbon {
	return FromTimestampMilli(timestamp, timezone...)
}
func CreateFromTimestampMicro(timestamp int64, timezone ...string) *Carbon {
	return FromTimestampMicro(timestamp, timezone...)
}
func CreateFromTimestampNano(timestamp int64, timezone ...string) *Carbon {
	return FromTimestampNano(timestamp, timezone...)
}
func CreateFromDateTime(year int, month int, day int, hour int, minute int, second int, timezone ...string) *Carbon {
	return FromDateTime(year, month, day, hour, minute, second, timezone...)
}
func CreateFromDateTimeMilli(year int, month int, day int, hour int, minute int, second int, millisecond int, timezone ...string) *Carbon {
	return FromDateTimeMilli(year, month, day, hour, minute, second, millisecond, timezone...)
}
func CreateFromDateTimeMicro(year int, month int, day int, hour int, minute int, second int, microsecond int, timezone ...string) *Carbon {
	return FromDateTimeMicro(year, month, day, hour, minute, second, microsecond, timezone...)
}
func CreateFromDateTimeNano(year int, month int, day int, hour int, minute int, second int, nanosecond int, timezone ...string) *Carbon {
	return FromDateTimeNano(year, month, day, hour, minute, second, nanosecond, timezone...)
}
func CreateFromDate(year int, month int, day int, timezone ...string) *Carbon {
	return FromDate(year, month, day, timezone...)
}
func CreateFromDateMilli(year int, month int, day int, millisecond int, timezone ...string) *Carbon {
	return FromDateMilli(year, month, day, millisecond, timezone...)
}
func CreateFromDateMicro(year int, month int, day int, microsecond int, timezone ...string) *Carbon {
	return FromDateMicro(year, month, day, microsecond, timezone...)
}
func CreateFromDateNano(year int, month int, day int, nanosecond int, timezone ...string) *Carbon {
	return FromDateNano(year, month, day, nanosecond, timezone...)
}
func CreateFromTime(hour int, minute int, second int, timezone ...string) *Carbon {
	return FromTime(hour, minute, second, timezone...)
}
func CreateFromTimeMilli(hour int, minute int, second int, millisecond int, timezone ...string) *Carbon {
	return FromTimeMilli(hour, minute, second, millisecond, timezone...)
}
func CreateFromTimeMicro(hour int, minute int, second int, microsecond int, timezone ...string) *Carbon {
	return FromTimeMicro(hour, minute, second, microsecond, timezone...)
}
func CreateFromTimeNano(hour int, minute int, second int, nanosecond int, timezone ...string) *Carbon {
	return FromTimeNano(hour, minute, second, nanosecond, timezone...)
}
func CreateFromStdTime(time StdTime, timezone ...string) *Carbon {
	return FromStdTime(time, timezone...)
}
func CreateFromLunar(year, month, day int, isLeapMonth bool) *Carbon {
	return FromLunar(year, month, day, isLeapMonth)
}
func CreateFromJulian(f float64) *Carbon             { return FromJulian(f) }
func CreateFromPersian(year, month, day int) *Carbon { return FromPersian(year, month, day) }
func CreateFromHebrew(year, month, day int) *Carbon  { return FromHebrew(year, month, day) }

func NewCarbon(t ...StdTime) *Carbon { return New(t...) }
func ParseByLayouts(value string, layouts []string, timezone ...string) *Carbon {
	return ParseByLayout(value, layouts, timezone...)
}
func ParseByFormats(value string, formats []string, timezone ...string) *Carbon {
	return ParseByFormat(value, formats, timezone...)
}
func Tomorrow(timezone ...string) *Carbon                   { return carbon.Tomorrow(timezone...) }
func Yesterday(timezone ...string) *Carbon                  { return carbon.Yesterday(timezone...) }
func Max(first *Carbon, rest ...*Carbon) *Carbon            { return carbon.Max(first, rest...) }
func Min(first *Carbon, rest ...*Carbon) *Carbon            { return carbon.Min(first, rest...) }
func MaxValue() *Carbon                                     { return carbon.MaxValue() }
func MinValue() *Carbon                                     { return carbon.MinValue() }
func MaxDuration() Duration                                 { return carbon.MaxDuration() }
func MinDuration() Duration                                 { return carbon.MinDuration() }
func Sleep(duration Duration)                               { carbon.Sleep(duration) }
func NewLanguage() *Language                                { return carbon.NewLanguage() }
func NewLayoutType[T LayoutTyper](c *Carbon) *LayoutType[T] { return carbon.NewLayoutType[T](c) }
func NewFormatType[T FormatTyper](c *Carbon) *FormatType[T] { return carbon.NewFormatType[T](c) }
func NewTimestampType[T TimestampTyper](c *Carbon) *TimestampType[T] {
	return carbon.NewTimestampType[T](c)
}
func SetDefault(d Default)                     { carbon.SetDefault(d) }
func ResetDefault()                            { carbon.ResetDefault() }
func DefaultLayout() string                    { return carbon.DefaultLayout }
func DefaultLocale() string                    { return carbon.DefaultLocale }
func DefaultWeekStartsAt() Weekday             { return carbon.DefaultWeekStartsAt }
func DefaultWeekendDays() []Weekday            { return append([]Weekday(nil), carbon.DefaultWeekendDays...) }
func SetLayout(layout string) *Carbon          { return carbon.SetLayout(layout) }
func SetFormat(format string) *Carbon          { return carbon.SetFormat(format) }
func SetLocation(loc *Location) *Carbon        { return carbon.SetLocation(loc) }
func SetWeekStartsAt(day Weekday) *Carbon      { return carbon.SetWeekStartsAt(day) }
func SetWeekendDays(days []Weekday) *Carbon    { return carbon.SetWeekendDays(days) }
func ErrFailedParse(value any) error           { return carbon.ErrFailedParse(value) }
func ErrFailedScan(value any) error            { return carbon.ErrFailedScan(value) }
func ErrInvalidTimestamp(value string) error   { return carbon.ErrInvalidTimestamp(value) }
func ErrNilLocation() error                    { return carbon.ErrNilLocation() }
func ErrNilLanguage() error                    { return carbon.ErrNilLanguage() }
func ErrInvalidLanguage(lang *Language) error  { return carbon.ErrInvalidLanguage(lang) }
func ErrEmptyLocale() error                    { return carbon.ErrEmptyLocale() }
func ErrNotExistLocale(locale string) error    { return carbon.ErrNotExistLocale(locale) }
func ErrEmptyResources() error                 { return carbon.ErrEmptyResources() }
func ErrEmptyTimezone() error                  { return carbon.ErrEmptyTimezone() }
func ErrInvalidTimezone(timezone string) error { return carbon.ErrInvalidTimezone(timezone) }
func ErrEmptyDuration() error                  { return carbon.ErrEmptyDuration() }
func ErrInvalidDuration(duration string) error { return carbon.ErrInvalidDuration(duration) }
func ErrEmptyLayout() error                    { return carbon.ErrEmptyLayout() }
func ErrMismatchedLayout(value, layout string) error {
	return carbon.ErrMismatchedLayout(value, layout)
}
func ErrEmptyFormat() error { return carbon.ErrEmptyFormat() }
func ErrMismatchedFormat(value, format string) error {
	return carbon.ErrMismatchedFormat(value, format)
}

// ErrorFactories provides access to upstream global error factory variables.
// Configure them before concurrent use.
type ErrorFactories struct {
	ErrFailedParse      *func(any) error
	ErrFailedScan       *func(any) error
	ErrInvalidTimestamp *func(string) error
	ErrNilLocation      *func() error
	ErrNilLanguage      *func() error
	ErrInvalidLanguage  *func(*Language) error
	ErrEmptyLocale      *func() error
	ErrNotExistLocale   *func(string) error
	ErrEmptyResources   *func() error
	ErrEmptyTimezone    *func() error
	ErrInvalidTimezone  *func(string) error
	ErrEmptyDuration    *func() error
	ErrInvalidDuration  *func(string) error
	ErrEmptyLayout      *func() error
	ErrMismatchedLayout *func(string, string) error
	ErrEmptyFormat      *func() error
	ErrMismatchedFormat *func(string, string) error
}

// GlobalErrorFactories returns pointers to the current upstream error factories.
func GlobalErrorFactories() ErrorFactories {
	return ErrorFactories{
		ErrFailedParse:      &carbon.ErrFailedParse,
		ErrFailedScan:       &carbon.ErrFailedScan,
		ErrInvalidTimestamp: &carbon.ErrInvalidTimestamp,
		ErrNilLocation:      &carbon.ErrNilLocation,
		ErrNilLanguage:      &carbon.ErrNilLanguage,
		ErrInvalidLanguage:  &carbon.ErrInvalidLanguage,
		ErrEmptyLocale:      &carbon.ErrEmptyLocale,
		ErrNotExistLocale:   &carbon.ErrNotExistLocale,
		ErrEmptyResources:   &carbon.ErrEmptyResources,
		ErrEmptyTimezone:    &carbon.ErrEmptyTimezone,
		ErrInvalidTimezone:  &carbon.ErrInvalidTimezone,
		ErrEmptyDuration:    &carbon.ErrEmptyDuration,
		ErrInvalidDuration:  &carbon.ErrInvalidDuration,
		ErrEmptyLayout:      &carbon.ErrEmptyLayout,
		ErrMismatchedLayout: &carbon.ErrMismatchedLayout,
		ErrEmptyFormat:      &carbon.ErrEmptyFormat,
		ErrMismatchedFormat: &carbon.ErrMismatchedFormat,
	}
}
