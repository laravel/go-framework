package db_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
)

func TestInExpandsCommonSlices(t *testing.T) {
	tests := []struct {
		name   string
		values any
		args   []any
	}{
		{"any", []any{"Hello", 2}, []any{"Hello", 2}},
		{"strings", []string{"Hello", "Draft"}, []any{"Hello", "Draft"}},
		{"ints", []int{1, 2}, []any{1, 2}},
		{"int64s", []int64{1, 2}, []any{int64(1), int64(2)}},
		{"uint64s", []uint64{1, 2}, []any{uint64(1), uint64(2)}},
		{"float64s", []float64{1.5, 2.5}, []any{1.5, 2.5}},
		{"an array", [2]int{1, 2}, []any{1, 2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr := db.In(tt.values)
			if expr.SQL != "?, ?" {
				t.Fatalf("In(%T) wrote %q, want two placeholders", tt.values, expr.SQL)
			}
			if diff := cmp.Diff(tt.args, expr.Args); diff != "" {
				t.Errorf("In(%T) bound (-want +got):\n%s", tt.values, diff)
			}
		})
	}
}

func TestInKeepsItsValuesWhenTheSliceChanges(t *testing.T) {
	values := []int{1, 2}
	expr := db.In(values)
	values[0] = 99

	if diff := cmp.Diff([]any{1, 2}, expr.Args); diff != "" {
		t.Errorf("changing the slice changed In's values (-want +got):\n%s", diff)
	}
}
