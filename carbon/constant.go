package carbon

import (
	"github.com/dromara/carbon/v2"
)

// timezone constants
const (
	Local = carbon.Local
	UTC   = carbon.UTC
	GMT   = carbon.GMT
	EET   = carbon.EET
	WET   = carbon.WET
	CET   = carbon.CET
	EST   = carbon.EST
	MST   = carbon.MST

	Cuba      = carbon.Cuba
	Egypt     = carbon.Egypt
	Eire      = carbon.Eire
	Greenwich = carbon.Greenwich
	Iceland   = carbon.Iceland
	Iran      = carbon.Iran
	Israel    = carbon.Israel
	Jamaica   = carbon.Jamaica
	Japan     = carbon.Japan
	Libya     = carbon.Libya
	Poland    = carbon.Poland
	Portugal  = carbon.Portugal
	PRC       = carbon.PRC
	Singapore = carbon.Singapore
	Turkey    = carbon.Turkey

	Shanghai   = carbon.Shanghai
	Chongqing  = carbon.Chongqing
	Harbin     = carbon.Harbin
	Urumqi     = carbon.Urumqi
	HongKong   = carbon.HongKong
	Macao      = carbon.Macao
	Taipei     = carbon.Taipei
	Tokyo      = carbon.Tokyo
	Saigon     = carbon.Saigon
	Seoul      = carbon.Seoul
	Bangkok    = carbon.Bangkok
	Dubai      = carbon.Dubai
	NewYork    = carbon.NewYork
	LosAngeles = carbon.LosAngeles
	Chicago    = carbon.Chicago
	Moscow     = carbon.Moscow
	London     = carbon.London
	Berlin     = carbon.Berlin
	Paris      = carbon.Paris
	Rome       = carbon.Rome
	Sydney     = carbon.Sydney
	Melbourne  = carbon.Melbourne
	Darwin     = carbon.Darwin
)

// month constants
const (
	January   = carbon.January
	February  = carbon.February
	March     = carbon.March
	April     = carbon.April
	May       = carbon.May
	June      = carbon.June
	July      = carbon.July
	August    = carbon.August
	September = carbon.September
	October   = carbon.October
	November  = carbon.November
	December  = carbon.December
)

// constellation constants
const (
	Aries       = carbon.Aries
	Taurus      = carbon.Taurus
	Gemini      = carbon.Gemini
	Cancer      = carbon.Cancer
	Leo         = carbon.Leo
	Virgo       = carbon.Virgo
	Libra       = carbon.Libra
	Scorpio     = carbon.Scorpio
	Sagittarius = carbon.Sagittarius
	Capricorn   = carbon.Capricorn
	Aquarius    = carbon.Aquarius
	Pisces      = carbon.Pisces
)

// week constants
const (
	Monday    = carbon.Monday
	Tuesday   = carbon.Tuesday
	Wednesday = carbon.Wednesday
	Thursday  = carbon.Thursday
	Friday    = carbon.Friday
	Saturday  = carbon.Saturday
	Sunday    = carbon.Sunday
)

// season constants
const (
	Spring = carbon.Spring
	Summer = carbon.Summer
	Autumn = carbon.Autumn
	Winter = carbon.Winter
)

// number constants
const (
	YearsPerMillennium = carbon.YearsPerMillennium
	YearsPerCentury    = carbon.YearsPerCentury
	YearsPerDecade     = carbon.YearsPerDecade
	QuartersPerYear    = carbon.QuartersPerYear
	MonthsPerYear      = carbon.MonthsPerYear
	MonthsPerQuarter   = carbon.MonthsPerQuarter
	WeeksPerNormalYear = carbon.WeeksPerNormalYear
	WeeksPerLongYear   = carbon.WeeksPerLongYear
	WeeksPerMonth      = carbon.WeeksPerMonth
	DaysPerLeapYear    = carbon.DaysPerLeapYear
	DaysPerNormalYear  = carbon.DaysPerNormalYear
	DaysPerWeek        = carbon.DaysPerWeek
	HoursPerWeek       = carbon.HoursPerWeek
	HoursPerDay        = carbon.HoursPerDay
	MinutesPerDay      = carbon.MinutesPerDay
	MinutesPerHour     = carbon.MinutesPerHour
	SecondsPerWeek     = carbon.SecondsPerWeek
	SecondsPerDay      = carbon.SecondsPerDay
	SecondsPerHour     = carbon.SecondsPerHour
	SecondsPerMinute   = carbon.SecondsPerMinute
)

// layout constants
const (
	ANSICLayout              = carbon.ANSICLayout
	UnixDateLayout           = carbon.UnixDateLayout
	RubyDateLayout           = carbon.RubyDateLayout
	RFC822Layout             = carbon.RFC822Layout
	RFC822ZLayout            = carbon.RFC822ZLayout
	RFC850Layout             = carbon.RFC850Layout
	RFC1123Layout            = carbon.RFC1123Layout
	RFC1123ZLayout           = carbon.RFC1123ZLayout
	RssLayout                = carbon.RssLayout
	KitchenLayout            = carbon.KitchenLayout
	RFC2822Layout            = carbon.RFC2822Layout
	CookieLayout             = carbon.CookieLayout
	RFC3339Layout            = carbon.RFC3339Layout
	RFC3339MilliLayout       = carbon.RFC3339MilliLayout
	RFC3339MicroLayout       = carbon.RFC3339MicroLayout
	RFC3339NanoLayout        = carbon.RFC3339NanoLayout
	ISO8601Layout            = carbon.ISO8601Layout
	ISO8601MilliLayout       = carbon.ISO8601MilliLayout
	ISO8601MicroLayout       = carbon.ISO8601MicroLayout
	ISO8601NanoLayout        = carbon.ISO8601NanoLayout
	RFC1036Layout            = carbon.RFC1036Layout
	RFC7231Layout            = carbon.RFC7231Layout
	DayDateTimeLayout        = carbon.DayDateTimeLayout
	DateTimeLayout           = carbon.DateTimeLayout
	DateTimeMilliLayout      = carbon.DateTimeMilliLayout
	DateTimeMicroLayout      = carbon.DateTimeMicroLayout
	DateTimeNanoLayout       = carbon.DateTimeNanoLayout
	ShortDateTimeLayout      = carbon.ShortDateTimeLayout
	ShortDateTimeMilliLayout = carbon.ShortDateTimeMilliLayout
	ShortDateTimeMicroLayout = carbon.ShortDateTimeMicroLayout
	ShortDateTimeNanoLayout  = carbon.ShortDateTimeNanoLayout
	DateLayout               = carbon.DateLayout
	DateMilliLayout          = carbon.DateMilliLayout
	DateMicroLayout          = carbon.DateMicroLayout
	DateNanoLayout           = carbon.DateNanoLayout
	ShortDateLayout          = carbon.ShortDateLayout
	ShortDateMilliLayout     = carbon.ShortDateMilliLayout
	ShortDateMicroLayout     = carbon.ShortDateMicroLayout
	ShortDateNanoLayout      = carbon.ShortDateNanoLayout
	TimeLayout               = carbon.TimeLayout
	TimeMilliLayout          = carbon.TimeMilliLayout
	TimeMicroLayout          = carbon.TimeMicroLayout
	TimeNanoLayout           = carbon.TimeNanoLayout
	ShortTimeLayout          = carbon.ShortTimeLayout
	ShortTimeMilliLayout     = carbon.ShortTimeMilliLayout
	ShortTimeMicroLayout     = carbon.ShortTimeMicroLayout
	ShortTimeNanoLayout      = carbon.ShortTimeNanoLayout
)

// format constants
const (
	AtomFormat     = carbon.AtomFormat
	ANSICFormat    = carbon.ANSICFormat
	CookieFormat   = carbon.CookieFormat
	KitchenFormat  = carbon.KitchenFormat
	RssFormat      = carbon.RssFormat
	RubyDateFormat = carbon.RubyDateFormat
	UnixDateFormat = carbon.UnixDateFormat

	RFC1036Format      = carbon.RFC1036Format
	RFC1123Format      = carbon.RFC1123Format
	RFC1123ZFormat     = carbon.RFC1123ZFormat
	RFC2822Format      = carbon.RFC2822Format
	RFC3339Format      = carbon.RFC3339Format
	RFC3339MilliFormat = carbon.RFC3339MilliFormat
	RFC3339MicroFormat = carbon.RFC3339MicroFormat
	RFC3339NanoFormat  = carbon.RFC3339NanoFormat
	RFC7231Format      = carbon.RFC7231Format
	RFC822Format       = carbon.RFC822Format
	RFC822ZFormat      = carbon.RFC822ZFormat
	RFC850Format       = carbon.RFC850Format

	ISO8601Format      = carbon.ISO8601Format
	ISO8601MilliFormat = carbon.ISO8601MilliFormat
	ISO8601MicroFormat = carbon.ISO8601MicroFormat
	ISO8601NanoFormat  = carbon.ISO8601NanoFormat

	ISO8601ZuluFormat      = carbon.ISO8601ZuluFormat
	ISO8601ZuluMilliFormat = carbon.ISO8601ZuluMilliFormat
	ISO8601ZuluMicroFormat = carbon.ISO8601ZuluMicroFormat
	ISO8601ZuluNanoFormat  = carbon.ISO8601ZuluNanoFormat

	FormattedDateFormat    = carbon.FormattedDateFormat
	FormattedDayDateFormat = carbon.FormattedDayDateFormat

	DayDateTimeFormat        = carbon.DayDateTimeFormat
	DateTimeFormat           = carbon.DateTimeFormat
	DateTimeMilliFormat      = carbon.DateTimeMilliFormat
	DateTimeMicroFormat      = carbon.DateTimeMicroFormat
	DateTimeNanoFormat       = carbon.DateTimeNanoFormat
	ShortDateTimeFormat      = carbon.ShortDateTimeFormat
	ShortDateTimeMilliFormat = carbon.ShortDateTimeMilliFormat
	ShortDateTimeMicroFormat = carbon.ShortDateTimeMicroFormat
	ShortDateTimeNanoFormat  = carbon.ShortDateTimeNanoFormat

	DateFormat           = carbon.DateFormat
	DateMilliFormat      = carbon.DateMilliFormat
	DateMicroFormat      = carbon.DateMicroFormat
	DateNanoFormat       = carbon.DateNanoFormat
	ShortDateFormat      = carbon.ShortDateFormat
	ShortDateMilliFormat = carbon.ShortDateMilliFormat
	ShortDateMicroFormat = carbon.ShortDateMicroFormat
	ShortDateNanoFormat  = carbon.ShortDateNanoFormat

	TimeFormat           = carbon.TimeFormat
	TimeMilliFormat      = carbon.TimeMilliFormat
	TimeMicroFormat      = carbon.TimeMicroFormat
	TimeNanoFormat       = carbon.TimeNanoFormat
	ShortTimeFormat      = carbon.ShortTimeFormat
	ShortTimeMilliFormat = carbon.ShortTimeMilliFormat
	ShortTimeMicroFormat = carbon.ShortTimeMicroFormat
	ShortTimeNanoFormat  = carbon.ShortTimeNanoFormat

	TimestampFormat      = carbon.TimestampFormat
	TimestampMilliFormat = carbon.TimestampMilliFormat
	TimestampMicroFormat = carbon.TimestampMicroFormat
	TimestampNanoFormat  = carbon.TimestampNanoFormat
)
