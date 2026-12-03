package carbon_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	upstream "github.com/dromara/carbon/v2"
	laravel "go.laravel.com"
	"go.laravel.com/carbon"
	"go.laravel.com/date"
	"go.laravel.com/laraveltest"
)

func TestDefaultsAndClock(t *testing.T) {
	zone, locale := carbon.DefaultTimezone(), upstream.DefaultLocale
	t.Cleanup(func() {
		carbon.ClearTestNow()
		carbon.SetTimezone(zone)
		carbon.SetLocale(locale)
	})
	carbon.SetTimezone(carbon.Shanghai)
	carbon.SetLocale("zh-CN")
	if got := carbon.DefaultTimezone(); got != carbon.Shanghai {
		t.Errorf("timezone = %q", got)
	}
	if got := carbon.Parse("2020-08-05").Locale(); got != "zh-CN" {
		t.Errorf("locale = %q", got)
	}
	carbon.SetTestNow(carbon.Parse("2020-08-05 13:14:15", carbon.Shanghai))
	if got := carbon.Now().ToDateTimeString(); got != "2020-08-05 13:14:15" {
		t.Errorf("now = %q", got)
	}
	carbon.ClearTestNow()
	if carbon.IsTestNow() {
		t.Error("test clock remains set")
	}
}

func TestConstructors(t *testing.T) {
	carbon.SetTestNow(carbon.Parse("2020-08-05 13:14:15", carbon.UTC))
	t.Cleanup(carbon.ClearTestNow)
	standard := time.Date(2020, 8, 5, 13, 14, 15, 123456789, time.UTC)
	cases := []struct {
		name  string
		value *carbon.Carbon
		want  string
	}{
		{"new zero", carbon.New(), "0001-01-01 00:00:00.000000000"},
		{"zero", carbon.ZeroValue(), "0001-01-01 00:00:00.000000000"},
		{"epoch", carbon.EpochValue(), "1970-01-01 00:00:00.000000000"},
		{"new standard", carbon.New(standard), "2020-08-05 13:14:15.123456789"},
		{"seconds", carbon.FromTimestamp(1596633255, carbon.UTC), "2020-08-05 13:14:15.000000000"},
		{"milliseconds", carbon.FromTimestampMilli(1596633255123, carbon.UTC), "2020-08-05 13:14:15.123000000"},
		{"microseconds", carbon.FromTimestampMicro(1596633255123456, carbon.UTC), "2020-08-05 13:14:15.123456000"},
		{"nanoseconds", carbon.FromTimestampNano(1596633255123456789, carbon.UTC), "2020-08-05 13:14:15.123456789"},
		{"datetime milliseconds", carbon.FromDateTimeMilli(2020, 8, 5, 13, 14, 15, 123, carbon.UTC), "2020-08-05 13:14:15.123000000"},
		{"datetime microseconds", carbon.FromDateTimeMicro(2020, 8, 5, 13, 14, 15, 123456, carbon.UTC), "2020-08-05 13:14:15.123456000"},
		{"datetime nanoseconds", carbon.FromDateTimeNano(2020, 8, 5, 13, 14, 15, 123456789, carbon.UTC), "2020-08-05 13:14:15.123456789"},
		{"date", carbon.FromDate(2020, 8, 5, carbon.UTC), "2020-08-05 00:00:00.000000000"},
		{"date milliseconds", carbon.FromDateMilli(2020, 8, 5, 123, carbon.UTC), "2020-08-05 00:00:00.123000000"},
		{"date microseconds", carbon.FromDateMicro(2020, 8, 5, 123456, carbon.UTC), "2020-08-05 00:00:00.123456000"},
		{"date nanoseconds", carbon.FromDateNano(2020, 8, 5, 123456789, carbon.UTC), "2020-08-05 00:00:00.123456789"},
		{"time", carbon.FromTime(13, 14, 15, carbon.UTC), "2020-08-05 13:14:15.000000000"},
		{"time milliseconds", carbon.FromTimeMilli(13, 14, 15, 123, carbon.UTC), "2020-08-05 13:14:15.123000000"},
		{"time microseconds", carbon.FromTimeMicro(13, 14, 15, 123456, carbon.UTC), "2020-08-05 13:14:15.123456000"},
		{"time nanoseconds", carbon.FromTimeNano(13, 14, 15, 123456789, carbon.UTC), "2020-08-05 13:14:15.123456789"},
		{"lunar", carbon.FromLunar(2023, 12, 11, false), "2024-01-20 16:00:00.000000000"},
		{"julian", carbon.FromJulian(2451544.5), "2000-01-01 00:00:00.000000000"},
		{"persian", carbon.FromPersian(1402, 10, 11), "2024-01-01 00:00:00.000000000"},
		{"hebrew", carbon.FromHebrew(5784, 10, 20), "2024-01-01 12:00:00.000000000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.value.Error != nil {
				t.Fatal(tc.value.Error)
			}
			if got := tc.value.StdTime().Format("2006-01-02 15:04:05.000000000"); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInvalidInputAndFormatting(t *testing.T) {
	for name, value := range map[string]*carbon.Carbon{
		"invalid date":     carbon.Parse("not a date", carbon.UTC),
		"invalid layout":   carbon.ParseByLayout("not a date", "2006-01-02", carbon.UTC),
		"invalid format":   carbon.ParseByFormat("not a date", "Y-m-d", carbon.UTC),
		"invalid timezone": carbon.Parse("2020-08-05", "Invalid/Timezone"),
	} {
		t.Run(name, func(t *testing.T) {
			if !value.HasError() || value.Error == nil {
				t.Error("expected an error for invalid input")
			}
		})
	}
	value := carbon.Parse("2020-08-05 13:14:15", carbon.UTC)
	if got := value.Layout("2006/01/02 15:04"); got != "2020/08/05 13:14" {
		t.Errorf("Go layout = %q", got)
	}
	if got := value.Format("Y/m/d H:i"); got != "2020/08/05 13:14" {
		t.Errorf("PHP format = %q", got)
	}
}

func TestCarbonIntegration(t *testing.T) {
	want := "2020-08-05 13:14:15"
	for name, value := range map[string]*carbon.Carbon{
		"layout":        carbon.ParseByLayout(want, carbon.DateTimeLayout, carbon.UTC),
		"layouts":       carbon.ParseByLayout(want, []string{carbon.DateTimeLayout}, carbon.UTC),
		"format":        carbon.ParseByFormat(want, "Y-m-d H:i:s", carbon.UTC),
		"formats":       carbon.ParseByFormat(want, []string{"Y-m-d H:i:s"}, carbon.UTC),
		"date parts":    carbon.FromDateTime(2020, 8, 5, 13, 14, 15, carbon.UTC),
		"standard time": carbon.FromStdTime(time.Date(2020, 8, 5, 13, 14, 15, 0, time.UTC)),
	} {
		t.Run(name, func(t *testing.T) {
			if got := value.ToDateTimeString(); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}

	value := carbon.NewDateTime(carbon.Parse(want, carbon.UTC))
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(encoded); got != `"2020-08-05 13:14:15"` {
		t.Errorf("encoded date = %s", got)
	}
}

func TestCarbonTestClock(t *testing.T) {
	carbon.SetTestNow(carbon.Parse("2020-08-05 13:14:15", carbon.UTC))
	t.Cleanup(carbon.ClearTestNow)
	if !carbon.IsTestNow() {
		t.Fatal("test clock was not set")
	}
	if got := carbon.Now(carbon.UTC).ToDateTimeString(); got != "2020-08-05 13:14:15" {
		t.Errorf("test clock = %q", got)
	}
	carbon.ClearTestNow()
	if carbon.IsTestNow() {
		t.Fatal("test clock was not cleared")
	}
}

func TestOfficialConstructors(t *testing.T) {
	carbon.SetTestNow(carbon.Parse("2020-08-05 13:14:15", carbon.UTC))
	t.Cleanup(carbon.ClearTestNow)
	cases := map[string]*carbon.Carbon{
		"new":            carbon.NewCarbon(time.Date(2020, 8, 5, 13, 14, 15, 0, time.UTC)),
		"seconds":        carbon.CreateFromTimestamp(1596633255, carbon.UTC),
		"milliseconds":   carbon.CreateFromTimestampMilli(1596633255000, carbon.UTC),
		"microseconds":   carbon.CreateFromTimestampMicro(1596633255000000, carbon.UTC),
		"nanoseconds":    carbon.CreateFromTimestampNano(1596633255000000000, carbon.UTC),
		"datetime":       carbon.CreateFromDateTime(2020, 8, 5, 13, 14, 15, carbon.UTC),
		"datetime milli": carbon.CreateFromDateTimeMilli(2020, 8, 5, 13, 14, 15, 0, carbon.UTC),
		"datetime micro": carbon.CreateFromDateTimeMicro(2020, 8, 5, 13, 14, 15, 0, carbon.UTC),
		"datetime nano":  carbon.CreateFromDateTimeNano(2020, 8, 5, 13, 14, 15, 0, carbon.UTC),
		"time":           carbon.CreateFromTime(13, 14, 15, carbon.UTC),
		"time milli":     carbon.CreateFromTimeMilli(13, 14, 15, 0, carbon.UTC),
		"time micro":     carbon.CreateFromTimeMicro(13, 14, 15, 0, carbon.UTC),
		"time nano":      carbon.CreateFromTimeNano(13, 14, 15, 0, carbon.UTC),
		"standard time":  carbon.CreateFromStdTime(time.Date(2020, 8, 5, 13, 14, 15, 0, time.UTC)),
		"layouts":        carbon.ParseByLayouts("2020-08-05 13:14:15", []string{carbon.DateTimeLayout}, carbon.UTC),
		"formats":        carbon.ParseByFormats("2020-08-05 13:14:15", []string{"Y-m-d H:i:s"}, carbon.UTC),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			if value.Error != nil {
				t.Fatal(value.Error)
			}
			if got := value.ToDateTimeString(); got != "2020-08-05 13:14:15" {
				t.Errorf("got %q", got)
			}
		})
	}
	for name, value := range map[string]*carbon.Carbon{
		"date":       carbon.CreateFromDate(2020, 8, 5, carbon.UTC),
		"date milli": carbon.CreateFromDateMilli(2020, 8, 5, 0, carbon.UTC),
		"date micro": carbon.CreateFromDateMicro(2020, 8, 5, 0, carbon.UTC),
		"date nano":  carbon.CreateFromDateNano(2020, 8, 5, 0, carbon.UTC),
	} {
		t.Run(name, func(t *testing.T) {
			if value.Error != nil {
				t.Fatal(value.Error)
			}
			if got := value.ToDateString(); got != "2020-08-05" {
				t.Errorf("got %q", got)
			}
		})
	}
	for name, tc := range map[string]struct {
		value *carbon.Carbon
		want  string
	}{
		"lunar":   {carbon.CreateFromLunar(2023, 12, 11, false), "2024-01-20"},
		"julian":  {carbon.CreateFromJulian(2451544.5), "2000-01-01"},
		"persian": {carbon.CreateFromPersian(1402, 10, 11), "2024-01-01"},
		"hebrew":  {carbon.CreateFromHebrew(5784, 10, 20), "2024-01-01"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.value.Error != nil {
				t.Fatal(tc.value.Error)
			}
			if got := tc.value.ToDateString(carbon.UTC); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOfficialClockAndExtremes(t *testing.T) {
	now := carbon.Parse("2020-08-05 13:14:15", carbon.UTC)
	carbon.SetTestNow(now)
	t.Cleanup(carbon.ClearTestNow)
	yesterday, tomorrow := carbon.Yesterday(carbon.UTC), carbon.Tomorrow(carbon.UTC)
	if yesterday.ToDateString() != "2020-08-04" || tomorrow.ToDateString() != "2020-08-06" {
		t.Fatal("unexpected adjacent dates")
	}
	if !carbon.Min(now, yesterday, tomorrow).Eq(yesterday) || !carbon.Max(now, yesterday, tomorrow).Eq(tomorrow) {
		t.Fatal("unexpected extremes")
	}
	if carbon.MinValue().StdTime().Year() != 1 || carbon.MaxValue().StdTime().Year() != 9999 {
		t.Fatal("unexpected time bounds")
	}
	if carbon.MinDuration() != -1<<63 || carbon.MaxDuration() != 1<<63-1 {
		t.Fatal("unexpected duration bounds")
	}
	carbon.Sleep(time.Second)
	if got := carbon.Now(carbon.UTC).ToDateTimeString(); got != "2020-08-05 13:14:16" {
		t.Errorf("sleep: %q", got)
	}
}

func TestOfficialDefaults(t *testing.T) {
	original := carbon.Default{Layout: carbon.DefaultLayout(), Timezone: carbon.DefaultTimezone(), Locale: carbon.DefaultLocale(), WeekStartsAt: carbon.DefaultWeekStartsAt(), WeekendDays: carbon.DefaultWeekendDays()}
	t.Cleanup(func() { carbon.ResetDefault(); carbon.SetDefault(original) })
	carbon.ResetDefault()
	for _, c := range []*carbon.Carbon{
		carbon.SetLayout("2006/01/02"), carbon.SetFormat("Y-m-d"), carbon.SetLocation(time.UTC),
		carbon.SetWeekStartsAt(time.Sunday), carbon.SetWeekendDays([]carbon.Weekday{time.Friday}),
	} {
		if c.Error != nil {
			t.Fatal(c.Error)
		}
	}
	if carbon.DefaultLayout() != "2006-01-02" || carbon.DefaultTimezone() != "UTC" || carbon.DefaultWeekStartsAt() != time.Sunday || len(carbon.DefaultWeekendDays()) != 1 {
		t.Fatal("default setters failed")
	}
	carbon.SetDefault(carbon.Default{Layout: "2006/01/02", Timezone: carbon.Shanghai, Locale: "zh-CN", WeekStartsAt: time.Monday, WeekendDays: []carbon.Weekday{time.Saturday, time.Sunday}})
	if carbon.DefaultLayout() != "2006/01/02" || carbon.DefaultTimezone() != carbon.Shanghai || carbon.DefaultLocale() != "zh-CN" || carbon.DefaultWeekStartsAt() != time.Monday || len(carbon.DefaultWeekendDays()) != 2 {
		t.Fatal("SetDefault failed")
	}
	days := carbon.DefaultWeekendDays()
	days[0] = time.Wednesday
	if carbon.DefaultWeekendDays()[0] != time.Saturday {
		t.Fatal("weekend slice mutated global defaults")
	}
	if carbon.SetTimezone("invalid/timezone").Error == nil || carbon.SetLocale("invalid-locale").Error == nil {
		t.Fatal("invalid default settings should return errors")
	}
	if carbon.NewLanguage() == nil {
		t.Fatal("nil language")
	}
}

func TestOfficialErrors(t *testing.T) {
	for name, err := range map[string]error{
		"parse": carbon.ErrFailedParse("x"), "scan": carbon.ErrFailedScan("x"),
		"timestamp": carbon.ErrInvalidTimestamp("x"), "location": carbon.ErrNilLocation(),
		"language nil": carbon.ErrNilLanguage(), "language invalid": carbon.ErrInvalidLanguage(carbon.NewLanguage()),
		"locale empty": carbon.ErrEmptyLocale(), "locale missing": carbon.ErrNotExistLocale("x"),
		"resources": carbon.ErrEmptyResources(), "timezone empty": carbon.ErrEmptyTimezone(),
		"timezone invalid": carbon.ErrInvalidTimezone("x"), "duration empty": carbon.ErrEmptyDuration(),
		"duration invalid": carbon.ErrInvalidDuration("x"), "layout empty": carbon.ErrEmptyLayout(),
		"layout mismatch": carbon.ErrMismatchedLayout("x", "y"), "format empty": carbon.ErrEmptyFormat(),
		"format mismatch": carbon.ErrMismatchedFormat("x", "y"),
	} {
		t.Run(name, func(t *testing.T) {
			if err == nil || err.Error() == "" {
				t.Fatal("missing error")
			}
		})
	}
}

func TestGlobalErrorFactories(t *testing.T) {
	factories := carbon.GlobalErrorFactories()
	original := *factories.ErrEmptyLocale
	t.Cleanup(func() { *factories.ErrEmptyLocale = original })
	*factories.ErrEmptyLocale = func() error { return errors.New("custom locale error") }
	if got := carbon.ErrEmptyLocale().Error(); got != "custom locale error" {
		t.Errorf("error = %q", got)
	}
}

func TestConversionFromApplicationClock(t *testing.T) {
	first := laraveltest.New(t, laravel.Options{})
	second := laraveltest.New(t, laravel.Options{})
	at := time.Date(2030, time.March, 4, 15, 30, 45, 123456789, time.UTC)
	other := time.Date(2040, time.January, 2, 4, 0, 0, 0, time.UTC)
	first.TravelTo(at)
	second.TravelTo(other)

	value := carbon.FromStdTime(date.Now(first.Context()), carbon.Shanghai)
	if value.Error != nil || !value.StdTime().Equal(at) || value.ToDateTimeString() != "2030-03-04 23:30:45" {
		t.Fatalf("first clock = %v, error = %v", value.StdTime(), value.Error)
	}
	first.Travel(time.Hour)
	if got := carbon.FromStdTime(date.Now(first.Context()), carbon.UTC); got.Error != nil || !got.StdTime().Equal(at.Add(time.Hour)) {
		t.Fatalf("advanced clock = %v, error = %v", got.StdTime(), got.Error)
	}
	if got := carbon.FromStdTime(date.Now(second.Context())); got.Error != nil || !got.StdTime().Equal(other) {
		t.Fatalf("second clock = %v, error = %v", got.StdTime(), got.Error)
	}
}
