package search

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Filter is a condition that a search's documents pass, which
// [Builder.WhereEq] and the other Where methods add: the document's Column
// compares with Value by Op, or, with In and NotIn, equals one of Values, or
// none of them. A search keeps the documents that pass every one of its
// filters. An engine receives each value as the application passed it, as
// documents hold it, such as a time as Unix seconds.
type Filter struct {
	Column string
	Op     Op
	// Value is what a comparison compares Column with.
	Value any
	// Values are what In and NotIn compare Column with.
	Values []any
}

// Op is a [Filter]'s operator.
type Op int

// The operators of a [Filter].
const (
	Equal Op = iota
	NotEqual
	Less
	LessOrEqual
	Greater
	GreaterOrEqual
	In
	NotIn
)

// String returns the operator as SQL writes it, such as <= or not in.
func (op Op) String() string {
	return [...]string{"=", "!=", "<", "<=", ">", ">=", "in", "not in"}[op]
}

// list returns the filter of column against the slice values with op, In or
// NotIn, or an error for values that aren't a slice.
func list(column string, op Op, values any) (Filter, error) {
	rv := reflect.ValueOf(values)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		name := map[Op]string{In: "WhereIn", NotIn: "WhereNotIn"}[op]
		return Filter{}, fmt.Errorf("search: %s takes a slice of values for `%s`, but got %s", name, column, describe(values))
	}
	all := make([]any, rv.Len())
	for i := range rv.Len() {
		all[i] = rv.Index(i).Interface()
	}

	return Filter{Column: column, Op: op, Values: all}, nil
}

// describe returns v and its type for an error, such as "yesterday", a string.
func describe(v any) string {
	if v == nil {
		return "nil"
	}
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q, a string", s)
	}

	return fmt.Sprintf("%v, %s", v, article(fmt.Sprintf("%T", v)))
}

// article returns noun after a or an, such as an int64.
func article(noun string) string {
	if strings.ContainsAny(noun[:1], "aeiou") {
		return "an " + noun
	}

	return "a " + noun
}

// indexed returns f with its values as documents hold them, such as a time
// as Unix seconds.
func indexed(f Filter) Filter {
	f.Value = value(f.Value)
	if f.Values != nil {
		f.Values = slices.Clone(f.Values)
		for i, v := range f.Values {
			f.Values[i] = value(v)
		}
	}

	return f
}
