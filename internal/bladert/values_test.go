package bladert

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

type status string

func TestEqualFollowsGo(t *testing.T) {
	now := time.Now()
	tests := []struct {
		a, b any
		want bool
	}{
		{1, int64(1), true},
		{1, 1.0, true},
		{2, 1.5, false},
		{"a", "a", true},
		{status("paid"), "paid", true},
		{nil, nil, true},
		{nil, "", false},
		{true, true, true},
		{now, now.UTC(), true},
	}
	for _, test := range tests {
		got, err := equal(test.a, test.b)
		if err != nil || got != test.want {
			t.Errorf("equal(%#v, %#v) = %v, %v; want %v", test.a, test.b, got, err, test.want)
		}
	}
	if _, err := equal(1, "1"); err == nil || !strings.Contains(err.Error(), "mismatched types int and string") {
		t.Errorf(`equal(1, "1"): got %v, want a mismatched types error`, err)
	}
}

func TestCompareOrdersNumbersStringsAndTimes(t *testing.T) {
	now := time.Now()
	tests := []struct {
		a, b any
		want int
	}{
		{1, 2, -1},
		{2.5, 2, 1},
		{"b", "a", 1},
		{now, now.Add(time.Second), -1},
	}
	for _, test := range tests {
		got, err := compare(test.a, test.b)
		if err != nil || got != test.want {
			t.Errorf("compare(%#v, %#v) = %v, %v; want %v", test.a, test.b, got, err, test.want)
		}
	}
	for _, pair := range [][2]any{{1, "1"}, {true, false}} {
		if _, err := compare(pair[0], pair[1]); err == nil {
			t.Errorf("compare(%#v, %#v): want an error", pair[0], pair[1])
		}
	}
}

func TestArithmeticFollowsGo(t *testing.T) {
	tests := []struct {
		op   string
		a, b any
		want any
	}{
		{"/", 7, 2, int64(3)},
		{"/", 7.0, 2, 3.5},
		{"%", 7, 3, int64(1)},
		{"+", "a", "b", "ab"},
		{"*", 2, 1.5, 3.0},
		{"-", 1, 3, int64(-2)},
	}
	for _, test := range tests {
		got, err := arithmetic(test.op, test.a, test.b)
		if err != nil || got != test.want {
			t.Errorf("%#v %s %#v = %#v, %v; want %#v", test.a, test.op, test.b, got, err, test.want)
		}
	}
	errs := map[string][3]any{
		"integer division by zero": {"/", 1, 0},
		"needs integers":           {"%", 1.5, 1},
		"needs numbers":            {"+", "1", 1},
	}
	for want, test := range errs {
		if _, err := arithmetic(test[0].(string), test[1], test[2]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v %v %v: got %v, want an error containing %q", test[1], test[0], test[2], err, want)
		}
	}
}

func TestIndexReadsListsMapsAndStrings(t *testing.T) {
	tests := []struct {
		obj, key, want any
	}{
		{[]string{"a", "b"}, 1, "b"},
		{map[string]int{"a": 1}, "a", 1},
		{map[string]int{"a": 1}, "missing", 0},
		{"hey", 1, byte('e')},
		{nil, 0, nil},
	}
	for _, test := range tests {
		got, err := index(test.obj, test.key)
		if err != nil || got != test.want {
			t.Errorf("index(%#v, %#v) = %#v, %v; want %#v", test.obj, test.key, got, err, test.want)
		}
	}
	if _, err := index([]string{"a"}, 3); err == nil {
		t.Error("index out of range: want an error")
	}
}

func TestConvertToAndLength(t *testing.T) {
	tests := []struct {
		to    string
		value any
		want  any
	}{
		{"int", 3.9, 3},
		{"float64", 3, 3.0},
		{"string", status("paid"), "paid"},
		{"string", 'é', "é"},
		{"string", 65, "65"},
	}
	for _, test := range tests {
		got, err := convertTo(test.to, test.value)
		if err != nil || got != test.want {
			t.Errorf("%s(%#v) = %#v, %v; want %#v", test.to, test.value, got, err, test.want)
		}
	}
	if _, err := convertTo("int", "3"); err == nil {
		t.Error(`int("3"): want an error, as Go doesn't parse strings`)
	}
	for value, want := range map[any]int{"héy": 4, nil: 0} {
		if got, err := length(value); err != nil || got != want {
			t.Errorf("len(%#v) = %d, %v; want %d", value, got, err, want)
		}
	}
	if got, _ := length([]int{1, 2}); got != 2 {
		t.Errorf("len([]int{1, 2}) = %d", got)
	}
}

func TestForRangeCounts(t *testing.T) {
	tests := []struct {
		from, to, step any
		op             string
		want           []any
	}{
		{0, 3, 1, "<", []any{int64(0), int64(1), int64(2)}},
		{6, 0, -2, ">", []any{int64(6), int64(4), int64(2)}},
		{0, 1, 0.5, "<=", []any{0.0, 0.5, 1.0}},
		{3, 0, 1, "<", nil},
	}
	for _, test := range tests {
		got, err := forRange(test.from, test.to, test.step, test.op)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("forRange(%v, %v, %v, %s) = %#v, %v; want %#v", test.from, test.to, test.step, test.op, got, err, test.want)
		}
	}
	if _, err := forRange(0, 3, 0, "<"); err == nil {
		t.Error("a zero step: want an error")
	}
}
