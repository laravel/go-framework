package carbon_test

import (
	"encoding/json"
	"testing"

	"go.laravel.com/carbon"
)

func TestTypedJSONFormats(t *testing.T) {
	value := carbon.Parse("2020-08-05 13:14:15.123456789", carbon.UTC)
	if value.Error != nil {
		t.Fatal(value.Error)
	}
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"timestamp", carbon.NewTimestamp(value), `1596633255`},
		{"timestamp milli", carbon.NewTimestampMilli(value), `1596633255123`},
		{"timestamp micro", carbon.NewTimestampMicro(value), `1596633255123456`},
		{"timestamp nano", carbon.NewTimestampNano(value), `1596633255123456789`},
		{"datetime", carbon.NewDateTime(value), `"2020-08-05 13:14:15"`},
		{"datetime milli", carbon.NewDateTimeMilli(value), `"2020-08-05 13:14:15.123"`},
		{"datetime micro", carbon.NewDateTimeMicro(value), `"2020-08-05 13:14:15.123456"`},
		{"datetime nano", carbon.NewDateTimeNano(value), `"2020-08-05 13:14:15.123456789"`},
		{"date", carbon.NewDate(value), `"2020-08-05"`},
		{"date milli", carbon.NewDateMilli(value), `"2020-08-05.123"`},
		{"date micro", carbon.NewDateMicro(value), `"2020-08-05.123456"`},
		{"date nano", carbon.NewDateNano(value), `"2020-08-05.123456789"`},
		{"time", carbon.NewTime(value), `"13:14:15"`},
		{"time milli", carbon.NewTimeMilli(value), `"13:14:15.123"`},
		{"time micro", carbon.NewTimeMicro(value), `"13:14:15.123456"`},
		{"time nano", carbon.NewTimeNano(value), `"13:14:15.123456789"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("JSON = %s, want %s", got, tc.want)
			}
		})
	}
}

type customLayout string

func (customLayout) Layout() string { return "2006/01/02" }

type customFormat string

func (customFormat) Format() string { return "d-m-Y" }

type customTimestamp int64

func (customTimestamp) Precision() string { return carbon.PrecisionMillisecond }

func TestCustomSerializationTypes(t *testing.T) {
	value := carbon.Parse("2020-08-05 13:14:15", carbon.UTC)
	var timestamp *carbon.TimestampType[customTimestamp] = carbon.NewTimestampType[customTimestamp](value)
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"layout":    {carbon.NewLayoutType[customLayout](value), `"2020/08/05"`},
		"format":    {carbon.NewFormatType[customFormat](value), `"05-08-2020"`},
		"timestamp": {timestamp, `1596633255000`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("JSON = %s, want %s", got, tc.want)
			}
		})
	}
}
