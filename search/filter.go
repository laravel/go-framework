package search

import (
	"cmp"
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/db"
)

// Filter is a condition that a search's documents pass, which
// [Builder.Where] takes: a comparison from [Eq], [Ne], [Lt], [Le], [Gt],
// [Ge], [In], or [NotIn], or a group of filters from [And], [Or], and [Not]:
//
//	posts, err := search.Query[models.Post](q).
//		WhereEq("team_id", team.ID).
//		Where(search.Or(search.Eq("category", "coffee"), search.Eq("user_id", user.ID))).
//		Get(r)
//
// As in SQL, a comparison with a null field is false, so [Ne], [NotIn], and
// [Not] keep no document whose field is null. [Eq] and [Ne] with nil keep
// the documents whose field is null, or isn't.
//
// An engine receives each filter as a [Comparison], a [List], a [Null], an
// [All], or an [Any], with its values as documents hold them and each [Not]
// applied to the comparisons it covers, so Not(Eq("published", true)) arrives
// as a Comparison with NotEqual.
type Filter interface {
	isFilter()
}

// Comparison keeps the documents whose Column compares with Value by Op.
// Value is never nil: [Null] compares with null.
type Comparison struct {
	Column string
	Op     Op
	Value  any
}

// List keeps the documents whose Column equals one of Values, or, with Not,
// the documents whose Column isn't null and equals none of them.
type List struct {
	Column string
	Values []any
	Not    bool
}

// Null keeps the documents whose Column is null, or, with Not, isn't.
type Null struct {
	Column string
	Not    bool
}

// All keeps the documents that pass every filter. An engine never receives
// an empty All, which keeps every document.
type All []Filter

// Any keeps the documents that pass at least one filter. An engine never
// receives an empty Any, which keeps no document, so Laravel finds nothing
// without asking the engine.
type Any []Filter

// invalid is a filter that its constructor couldn't build, whose error the
// search's terminals return.
type invalid struct{ err error }

func (Comparison) isFilter() {}
func (List) isFilter()       {}
func (Null) isFilter()       {}
func (All) isFilter()        {}
func (Any) isFilter()        {}
func (invalid) isFilter()    {}

// Op is a [Comparison]'s operator.
type Op int

// The operators of a [Comparison].
const (
	Equal Op = iota
	NotEqual
	Less
	LessOrEqual
	Greater
	GreaterOrEqual
)

// String returns the operator as SQL writes it, such as <=.
func (op Op) String() string {
	return [...]string{"=", "!=", "<", "<=", ">", ">="}[op]
}

// negated returns the operator that keeps the documents op doesn't.
func (op Op) negated() Op {
	return [...]Op{NotEqual, Equal, GreaterOrEqual, Greater, LessOrEqual, Less}[op]
}

// Eq keeps the documents whose column equals value, or, when value is nil,
// whose column is null.
func Eq(column string, value any) Filter {
	if isNil(value) {
		return Null{Column: column}
	}

	return Comparison{Column: column, Op: Equal, Value: value}
}

// Ne keeps the documents whose column isn't null and doesn't equal value, or,
// when value is nil, whose column isn't null.
func Ne(column string, value any) Filter {
	if isNil(value) {
		return Null{Column: column, Not: true}
	}

	return Comparison{Column: column, Op: NotEqual, Value: value}
}

// Lt keeps the documents whose column is less than value.
func Lt(column string, value any) Filter {
	return Comparison{Column: column, Op: Less, Value: value}
}

// Le keeps the documents whose column is at most value.
func Le(column string, value any) Filter {
	return Comparison{Column: column, Op: LessOrEqual, Value: value}
}

// Gt keeps the documents whose column is greater than value.
func Gt(column string, value any) Filter {
	return Comparison{Column: column, Op: Greater, Value: value}
}

// Ge keeps the documents whose column is at least value.
func Ge(column string, value any) Filter {
	return Comparison{Column: column, Op: GreaterOrEqual, Value: value}
}

// In keeps the documents whose column equals one of values, a slice.
func In(column string, values any) Filter {
	return list(column, values, false, "In")
}

// NotIn keeps the documents whose column isn't null and equals none of
// values, a slice.
func NotIn(column string, values any) Filter {
	return list(column, values, true, "NotIn")
}

func list(column string, values any, not bool, name string) Filter {
	rv := reflect.ValueOf(values)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return invalid{fmt.Errorf("search: %s takes a slice of values for `%s`, but got %s", name, column, describe(values))}
	}
	all := make([]any, rv.Len())
	for i := range rv.Len() {
		all[i] = rv.Index(i).Interface()
	}

	return List{Column: column, Values: all, Not: not}
}

// And keeps the documents that pass every one of filters. With no filters,
// it keeps every document.
func And(filters ...Filter) Filter {
	return All(filters)
}

// Or keeps the documents that pass at least one of filters. With no
// filters, it keeps none.
func Or(filters ...Filter) Filter {
	return Any(filters)
}

// Not keeps the documents that filter doesn't, leaving out those whose
// compared fields are null, as SQL's not does.
func Not(filter Filter) Filter {
	switch f := filter.(type) {
	case Comparison:
		f.Op = f.Op.negated()
		return f
	case List:
		f.Not = !f.Not
		return f
	case Null:
		f.Not = !f.Not
		return f
	case All:
		negated := make(Any, len(f))
		for i, g := range f {
			negated[i] = Not(g)
		}
		return negated
	case Any:
		negated := make(All, len(f))
		for i, g := range f {
			negated[i] = Not(g)
		}
		return negated
	case invalid:
		return f
	}

	return invalid{fmt.Errorf("search: Not takes a filter, such as search.Eq(\"published\", true), but got %s", describe(filter))}
}

func isNil(v any) bool {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return true
		}
		rv = rv.Elem()
	}

	return !rv.IsValid()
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

// checkFilter returns filter with its values as the compared fields' Go types
// hold them, such as a time.Time for an RFC 3339 string, and its nested
// groups flattened, or nil for a filter that keeps every document, such as an
// empty And, or an empty Any for one that keeps none, such as an empty Or. It
// returns an error for a column a search can't filter by and a value of
// another type than its field's.
func (ix *index) checkFilter(filter Filter) (Filter, error) {
	switch f := filter.(type) {
	case Comparison:
		field, err := ix.filterField(f.Column)
		if err != nil {
			return nil, err
		}
		if isNil(f.Value) {
			return nil, fmt.Errorf("search: a filter compares `%s` with nil by %s; use search.Eq(%[1]q, nil) or search.Ne(%[1]q, nil) to keep the models whose `%[1]s` is null, or isn't", f.Column, f.Op)
		}
		if f.Value, err = ix.filterValue(field, f.Value); err != nil {
			return nil, err
		}
		return f, nil
	case List:
		field, err := ix.filterField(f.Column)
		if err != nil {
			return nil, err
		}
		values := make([]any, len(f.Values))
		for i, v := range f.Values {
			if isNil(v) {
				return nil, fmt.Errorf("search: In and NotIn can't compare `%s` with nil in a list; use search.Eq(%[1]q, nil) or search.Ne(%[1]q, nil) to keep the models whose `%[1]s` is null, or isn't", f.Column)
			}
			if values[i], err = ix.filterValue(field, v); err != nil {
				return nil, err
			}
		}
		f.Values = values
		return f, nil
	case Null:
		_, err := ix.filterField(f.Column)
		return f, err
	case All:
		var all All
		for _, g := range f {
			checked, err := ix.checkFilter(g)
			if err != nil {
				return nil, err
			}
			switch nested := checked.(type) {
			case nil:
			case All:
				all = append(all, nested...)
			case Any:
				// A filter that keeps no document keeps none here either...
				if len(nested) == 0 {
					return Any{}, nil
				}
				all = append(all, checked)
			default:
				all = append(all, checked)
			}
		}
		switch len(all) {
		case 0:
			return nil, nil
		case 1:
			return all[0], nil
		}
		return all, nil
	case Any:
		var anyOf Any
		for _, g := range f {
			checked, err := ix.checkFilter(g)
			if err != nil {
				return nil, err
			}
			switch nested := checked.(type) {
			case nil:
				// A filter that keeps every document keeps them all here too...
				return nil, nil
			case Any:
				anyOf = append(anyOf, nested...)
			default:
				anyOf = append(anyOf, checked)
			}
		}
		switch len(anyOf) {
		case 0:
			return Any{}, nil
		case 1:
			return anyOf[0], nil
		}
		return anyOf, nil
	case invalid:
		return nil, f.err
	}

	return nil, fmt.Errorf("search: Where takes filters, such as search.Eq(\"published\", true), but got %s", describe(filter))
}

// filterField returns the field a search filters by column, or an error that
// names the tag to add.
func (ix *index) filterField(column string) (Field, error) {
	if err := ix.check(column, "filter", func(f Field) bool { return f.Filter }); err != nil {
		return Field{}, err
	}
	f, _ := ix.Field(column)

	return f, nil
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

// filterValue returns v, which a filter compares the field f with, as f's Go
// type holds it: an integer as an int64 or uint64, a float as a float64, a
// time.Time or an RFC 3339 string as a time.Time, a text marshaler, such as
// a UUID, or its text as the field's type, and a string or a bool as itself.
// It returns an error for a value of another type, so a filter that would
// match nothing, or every row on some databases, fails instead.
func (ix *index) filterValue(f Field, v any) (any, error) {
	want := underlying(f.goType)
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	got := rv.Type()
	mismatch := func(pass string) error {
		return fmt.Errorf("search: a filter compares `%[1]s` of `%[2]s` with %[3]s, but `%[1]s` is %[4]s field; pass %[5]s", f.Column, ix.tagged(), describe(rv.Interface()), article(f.goType.String()), pass)
	}

	switch {
	case want == timeType:
		if got == timeType {
			return rv.Interface(), nil
		}
		if got.Kind() == reflect.String {
			if t, err := time.Parse(time.RFC3339, rv.String()); err == nil {
				return t, nil
			}
		}
		return nil, mismatch(`a time.Time or an RFC 3339 string, such as "2026-11-28T09:00:00Z"`)
	case marshalsText(want):
		if got == want {
			return rv.Interface(), nil
		}
		if got.Kind() != reflect.String {
			return nil, mismatch(fmt.Sprintf("a %s or its text", want))
		}
		if !reflect.PointerTo(want).Implements(textUnmarshaler) {
			return rv.String(), nil
		}
		parsed := reflect.New(want)
		if err := parsed.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(rv.String())); err != nil {
			return nil, fmt.Errorf("search: a filter compares `%s` of `%s` with %q, which isn't a valid %s: %w", f.Column, ix.tagged(), rv.String(), want, err)
		}
		return parsed.Elem().Interface(), nil
	case want.Kind() == reflect.String:
		if got.Kind() == reflect.String {
			return rv.String(), nil
		}
		return nil, mismatch("a string")
	case want.Kind() == reflect.Bool:
		if got.Kind() == reflect.Bool {
			return rv.Bool(), nil
		}
		return nil, mismatch("true or false")
	case want.Kind() == reflect.Float32 || want.Kind() == reflect.Float64:
		switch {
		case got.Kind() == reflect.Float32 || got.Kind() == reflect.Float64:
			return rv.Float(), nil
		case isInteger(got) && got.Kind() >= reflect.Uint:
			return float64(rv.Uint()), nil
		case isInteger(got):
			return float64(rv.Int()), nil
		}
		return nil, mismatch("a number")
	case isInteger(want):
		switch {
		case isInteger(got) && got.Kind() >= reflect.Uint:
			return rv.Uint(), nil
		case isInteger(got):
			return rv.Int(), nil
		}
		return nil, mismatch("an integer")
	}

	return rv.Interface(), nil
}

// indexed returns filter with its values as documents hold them, such as a
// time as Unix seconds.
func indexed(filter Filter) Filter {
	switch f := filter.(type) {
	case Comparison:
		f.Value = value(f.Value)
		return f
	case List:
		f.Values = values(f.Values)
		return f
	case All:
		all := make(All, len(f))
		for i, g := range f {
			all[i] = indexed(g)
		}
		return all
	case Any:
		anyOf := make(Any, len(f))
		for i, g := range f {
			anyOf[i] = indexed(g)
		}
		return anyOf
	}

	return filter
}

// filterColumns returns the columns that filter compares, in order, with
// repeats.
func filterColumns(filter Filter) []string {
	switch f := filter.(type) {
	case Comparison:
		return []string{f.Column}
	case List:
		return []string{f.Column}
	case Null:
		return []string{f.Column}
	case All:
		return groupColumns(f)
	case Any:
		return groupColumns(f)
	}

	return nil
}

func groupColumns(filters []Filter) []string {
	var columns []string
	for _, f := range filters {
		columns = append(columns, filterColumns(f)...)
	}

	return columns
}

// sql returns the SQL condition of filter, a checked filter, on the model's
// table, with its arguments.
func (ix *index) sql(dialect db.Dialect, filter Filter) (string, []any) {
	column := func(name string) string { return dialect.Quote(ix.table + "." + name) }
	switch f := filter.(type) {
	case Comparison:
		return column(f.Column) + " " + f.Op.String() + " ?", []any{f.Value}
	case List:
		switch {
		case len(f.Values) == 0 && f.Not:
			return column(f.Column) + " is not null", nil
		case len(f.Values) == 0:
			return "1 = 0", nil
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(f.Values)), ", ")
		return column(f.Column) + map[bool]string{false: " in (", true: " not in ("}[f.Not] + placeholders + ")", f.Values
	case Null:
		return column(f.Column) + map[bool]string{false: " is null", true: " is not null"}[f.Not], nil
	case All:
		return ix.sqlGroup(dialect, f, " and ")
	case Any:
		if len(f) == 0 {
			return "1 = 0", nil
		}
		return ix.sqlGroup(dialect, f, " or ")
	}

	return "1 = 1", nil
}

func (ix *index) sqlGroup(dialect db.Dialect, filters []Filter, join string) (string, []any) {
	conditions := make([]string, len(filters))
	var args []any
	for i, f := range filters {
		condition, more := ix.sql(dialect, f)
		conditions[i] = condition
		args = append(args, more...)
	}

	return "(" + strings.Join(conditions, join) + ")", args
}

// Passes reports whether the document passes every one of filters, which
// hold values as documents do, comparing as SQL does: a comparison with a
// null field is false, an empty [All] holds, and an empty [Any] doesn't. An
// engine that filters documents in memory may use it.
func (d Document) Passes(filters []Filter) bool {
	return !slices.ContainsFunc(filters, func(f Filter) bool { return !d.keeps(f) })
}

// keeps reports whether the document passes filter.
func (d Document) keeps(filter Filter) bool {
	switch f := filter.(type) {
	case Comparison:
		if d.Values[f.Column] == nil {
			return false
		}
		c := compareValues(d.Values[f.Column], f.Value)
		return [...]bool{c == 0, c != 0, c < 0, c <= 0, c > 0, c >= 0}[f.Op]
	case List:
		if d.Values[f.Column] == nil {
			return false
		}
		in := slices.ContainsFunc(f.Values, func(v any) bool { return compareValues(d.Values[f.Column], v) == 0 })
		return in != f.Not
	case Null:
		return (d.Values[f.Column] == nil) != f.Not
	case All:
		return d.Passes(f)
	case Any:
		return slices.ContainsFunc(f, d.keeps)
	}

	return false
}

// compareValues orders two values as documents hold them: numbers and bools
// by value, and other values as text.
func compareValues(a, b any) int {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return cmp.Compare(x, y)
		}
	}

	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// number returns v, as documents hold a number or a bool, as a float64.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}

	return 0, false
}
