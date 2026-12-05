# Carbon Dates and Times

`go.laravel.com/carbon` wraps [dromara/carbon](https://github.com/dromara/carbon) to provide date parsing, formatting, arithmetic, calendar conversion, and JSON serialization. `Carbon` is an alias of the upstream type, so its public methods are available directly.

```go
import "go.laravel.com/carbon"

now := carbon.Now(carbon.Shanghai)
if now.Error != nil {
    // Handle the error.
}

formatted := now.ToDateTimeString()
tomorrow := now.AddDay()
_, _ = formatted, tomorrow
```

## Parsing and Formatting

Check `Error` when handling external input. `Layout` uses Go time layouts; `Format` uses Carbon's PHP-style format strings.

```go
value := carbon.ParseByLayout("2026/12/03 14:30", "2006/01/02 15:04", carbon.Shanghai)
if value.Error != nil {
    // Handle the error.
}

value.Layout("2006-01-02 15:04:05") // 2026-12-03 14:30:00
value.Format("Y/m/d H:i")           // 2026/12/03 14:30
value.AddDays(7).ToDateString()      // 2026-12-10
```

`ParseByLayout` and `ParseByFormat` also accept slices of strings; `ParseByLayouts` and `ParseByFormats` provide multi-format entry points matching the upstream API. `AddDays` returns a new value, while instance setters such as `SetLocale` and `SetTimezone` modify the receiver. Call `Copy()` first if you need to preserve the original object.

## Application Clock and Testing

`carbon.Now()` uses Carbon's clock, independently of the framework's application-scoped clock. To use the time controlled by `Travel` or `Freeze` in application tests, convert `date.Now(ctx)`:

```go
import (
    "go.laravel.com/carbon"
    "go.laravel.com/date"
)

// ctx must carry the application scope.
now := carbon.FromStdTime(date.Now(ctx), carbon.Shanghai)
if now.Error != nil {
    // Handle the error.
}
```

Pass the converted value explicitly as a reference when comparing times. Some Carbon methods read Carbon's own clock when no reference time is supplied; for example, `createdAt.DiffForHumans(now)` uses the supplied `now`. `carbon.Now()`, `carbon.SetTestNow()`, and `carbon.ClearTestNow()` use Carbon's process-wide test clock and do not change the framework clock. Clear Carbon's test time after a test and do not modify it in parallel tests.

```go
carbon.SetTestNow(carbon.Parse("2026-12-03 14:30:00", carbon.UTC))
t.Cleanup(carbon.ClearTestNow)
```

## Time Zones, Locales, and Model Fields

Keep model time fields as `time.Time` and convert them when Carbon operations are needed. Use `value.StdTime()` to convert back to a standard time. Store and transmit times in UTC where appropriate, and use the user's time zone for display.

`carbon.SetLocale("zh-CN")` and `carbon.SetTimezone(...)` change process-wide defaults. Check the returned object's `Error` for failures. Configure these defaults during application startup, before concurrent use. When requests need different locales or time zones, configure each Carbon object instead:

```go
value := carbon.Parse("2026-12-03 14:30:00", carbon.Shanghai)
value.SetLocale("zh-CN")
if value.Error != nil {
    // Handle the error.
}
month := value.ToMonthString()
_ = month
```

Functions such as `carbon.DefaultLocale()` read the current defaults; `SetDefault` and `ResetDefault` change them. `GlobalErrorFactories()` provides access to upstream global error factories, which should likewise be configured before concurrent use.

## Timestamps and Custom Serialization

`Timestamp`, `TimestampMilli`, `TimestampMicro`, and `TimestampNano` provide JSON timestamps with second, millisecond, microsecond, and nanosecond precision. Their constructors, such as `NewTimestamp`, accept a Carbon object. `DateTime`, `Date`, `Time`, and their precision variants provide the corresponding JSON formats.

Custom types can use the generic `TimestampType[T]`, matching the upstream API:

```go
type MillisecondTimestamp int64

func (MillisecondTimestamp) Precision() string {
    return carbon.PrecisionMillisecond
}

func asMilliseconds(value *carbon.Carbon) *carbon.TimestampType[MillisecondTimestamp] {
    return carbon.NewTimestampType[MillisecondTimestamp](value)
}
```

The built-in second-precision type is named `TimestampSecondType`. Code that previously used the non-generic `carbon.TimestampType` must use `carbon.TimestampSecondType` instead; usage of `carbon.Timestamp` and `carbon.NewTimestamp` remains unchanged.
