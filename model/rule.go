package model

import (
	"context"
	"database/sql/driver"
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/internal/datetime"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

// Unique returns a [validation.Rule] that fails when T's table already contains
// a row whose column matches the field's value, such as an email address that
// is already registered:
//
//	rule.Field(&f.Email, rule.Required, rule.Email, model.Unique[User]())
//
// When column is omitted, Unique checks the column on T matching the validated
// field's name (such as "email" for Email). Pass a column name when the form
// field and model column differ:
//
//	rule.Field(&f.NewEmail, rule.Required, rule.Email, model.Unique[User]("email"))
//
// The query runs against the database connection attached to the validation
// context (which r.Validate sets to the request). Comparisons use the column's
// database collation, so a case-insensitive MySQL column treats
// "Taylor@example.com" and "taylor@example.com" as equal, while PostgreSQL
// compares strings strictly by default.
//
// Unique panics if T is not a model struct, if T is a join-row wrapper type, if
// more than one column is passed, or if column is not one of T's columns. When
// column is omitted, Validate panics if T has no column matching the validated
// field's name.
//
// Because Unique checks the table before the handler writes to it, two
// concurrent requests with the same value can both pass validation. Back the
// column with a unique index and translate constraint violations with
// [go.laravel.com/db.IsUniqueViolation].
func Unique[T any](column ...string) UniqueRule[T] {
	s := ruleSchema[T]("Unique")
	col := resolveRuleColumn(s, "Unique", column)

	return UniqueRule[T]{lookup: ruleLookup[T]{schema: s, column: col}}
}

// UniqueRule is the [validation.Rule] returned by [Unique].
type UniqueRule[T any] struct {
	lookup ruleLookup[T]
	ignore any
}

// Ignore excludes a row from the uniqueness check, such as allowing a user to
// save their profile without changing their own email address:
//
//	rule.Field(&f.Email, rule.Required, rule.Email, model.Unique[User]().Ignore(user))
//
// Pass a T value, a *T pointer, or a raw ID matching T's ID column. Passing nil
// or a typed nil pointer ignores no rows. Ignore panics if target is a struct
// or pointer to a struct other than T or T's ID type.
func (u UniqueRule[T]) Ignore(target any) UniqueRule[T] {
	s := u.lookup.modelSchema()
	if target == nil {
		u.ignore = nil

		return u
	}

	v := reflect.ValueOf(target)
	switch v.Type() {
	case s.model:
		u.ignore = s.keyOf(v)

		return u
	case reflect.PointerTo(s.model):
		if v.IsNil() {
			u.ignore = nil

			return u
		}
		u.ignore = s.keyOf(v.Elem())

		return u
	}

	t := v.Type()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct && t != s.key.typ {
		panic(fmt.Sprintf("model: Unique[%s].Ignore takes a %s, *%[1]s, or an ID, not %T", s.name, s.name, target))
	}
	if v.Kind() == reflect.Pointer && v.IsNil() {
		u.ignore = nil

		return u
	}

	u.ignore = target

	return u
}

// Where restricts the uniqueness check to rows where column equals value, or
// where column is NULL when value is nil:
//
//	model.Unique[Member]().Where("team_id", teamID)
//
// Where panics if column is not one of T's columns.
func (u UniqueRule[T]) Where(column string, value any) UniqueRule[T] {
	u.lookup = u.lookup.where(column, value)

	return u
}

// WhereGroup restricts the uniqueness check to rows matching the grouped query
// conditions built by filter, for predicates that [UniqueRule.Where] cannot
// express:
//
//	model.Unique[Member]().WhereGroup(func(q *model.Builder[Member]) *model.Builder[Member] {
//		return q.Where("role", "<>", "guest").OrWhereNull("left_at")
//	})
//
// Conditions are wrapped in parentheses so OrWhere clauses stay scoped to the
// group.
func (u UniqueRule[T]) WhereGroup(filter func(q *Builder[T]) *Builder[T]) UniqueRule[T] {
	u.lookup = u.lookup.whereGroup(filter)

	return u
}

// Message returns a copy of u that reports text when validation fails.
func (u UniqueRule[T]) Message(text string) UniqueRule[T] {
	u.lookup.message = text

	return u
}

// Validate queries the database and returns a [validation.Failure] if a
// matching row already exists, or any database query error.
func (u UniqueRule[T]) Validate(ctx context.Context, f validation.Field) error {
	s := u.lookup.modelSchema()
	l := u.lookup
	if u.ignore != nil {
		l = l.whereGroup(func(q *Builder[T]) *Builder[T] {
			return q.Where(s.key.Column, "<>", u.ignore)
		})
	}

	return l.check(ctx, f, "unique", true)
}

// Exists returns a [validation.Rule] that requires T's table to contain a row
// whose column matches the field's value, such as confirming a chosen category
// exists:
//
//	rule.Field(&f.CategoryID, rule.Required, model.Exists[Category]())
//
// When column is omitted, Exists checks T's ID column. Pass a column name to
// match against another column on T:
//
//	rule.Field(&f.CategorySlug, rule.Required, model.Exists[Category]("slug"))
//
// When validating elements of a list with [go.laravel.com/validation/rule.Each],
// Exists runs one query per item. Pair it with Max to bound list length and
// Bail to stop after the first failure.
//
// Exists panics if T is not a model struct, if T is a join-row wrapper type, if
// more than one column is passed, or if column is not one of T's columns.
func Exists[T any](column ...string) ExistsRule[T] {
	s := ruleSchema[T]("Exists")
	col := resolveRuleColumn(s, "Exists", column)
	if col == "" {
		col = s.key.Column
	}

	return ExistsRule[T]{lookup: ruleLookup[T]{schema: s, column: col}}
}

// ExistsRule is the [validation.Rule] returned by [Exists].
type ExistsRule[T any] struct {
	lookup ruleLookup[T]
}

// Where restricts the existence check to rows where column equals value, or
// where column is NULL when value is nil:
//
//	model.Exists[Category]().Where("archived_at", nil)
//
// Where panics if column is not one of T's columns.
func (e ExistsRule[T]) Where(column string, value any) ExistsRule[T] {
	e.lookup = e.lookup.where(column, value)

	return e
}

// WhereGroup restricts the existence check to rows matching the grouped query
// conditions built by filter, for predicates that [ExistsRule.Where] cannot
// express:
//
//	model.Exists[Category]().WhereGroup(func(q *model.Builder[Category]) *model.Builder[Category] {
//		return q.WhereEq("visibility", "public").OrWhereEq("owner_id", userID)
//	})
//
// Conditions are wrapped in parentheses so OrWhere clauses stay scoped to the
// group.
func (e ExistsRule[T]) WhereGroup(filter func(q *Builder[T]) *Builder[T]) ExistsRule[T] {
	e.lookup = e.lookup.whereGroup(filter)

	return e
}

// Message returns a copy of e that reports text when validation fails.
func (e ExistsRule[T]) Message(text string) ExistsRule[T] {
	e.lookup.message = text

	return e
}

// Validate queries the database and returns a [validation.Failure] if no
// matching row exists, or any database query error.
func (e ExistsRule[T]) Validate(ctx context.Context, f validation.Field) error {
	return e.lookup.check(ctx, f, "exists", false)
}

// ruleLookup is the model-backed query that UniqueRule and ExistsRule share.
type ruleLookup[T any] struct {
	schema  *schema
	column  string
	message string
	filters []func(q *Builder[T]) *Builder[T]
}

func (l ruleLookup[T]) modelSchema() *schema {
	if l.schema != nil {
		return l.schema
	}

	return ruleSchema[T]("Rule")
}

func (l ruleLookup[T]) where(column string, value any) ruleLookup[T] {
	s := l.modelSchema()
	if value == nil {
		s.column(column)

		return l.whereGroup(func(q *Builder[T]) *Builder[T] {
			return q.WhereNull(column)
		})
	}
	if _, embedded := s.embedded(column); !embedded {
		s.column(column)
	}

	return l.whereGroup(func(q *Builder[T]) *Builder[T] {
		return q.Where(column, "=", value)
	})
}

func (l ruleLookup[T]) whereGroup(filter func(q *Builder[T]) *Builder[T]) ruleLookup[T] {
	l.filters = append(slices.Clip(l.filters), filter)

	return l
}

// check fails the field with rule when a row whose column holds the field's
// value exists, or doesn't, as failIfFound says. A list, an object, or an
// upload has no value to compare with a column, so it always fails.
func (l ruleLookup[T]) check(ctx context.Context, f validation.Field, rule string, failIfFound bool) error {
	s := l.modelSchema()
	col := l.column
	if col == "" {
		col = inferRuleColumn(s, f.Path)
	}

	value, ok := ruleQueryValue(f)
	if !ok {
		return &validation.Failure{Rule: rule, Message: l.message}
	}

	q := Query[T]().Where(col, "=", value)
	for _, filter := range l.filters {
		q = q.WhereGroup(filter)
	}
	found, err := q.Exists(ctx)
	if err != nil || found != failIfFound {
		return err
	}

	return &validation.Failure{Rule: rule, Message: l.message}
}

func ruleQueryValue(f validation.Field) (any, bool) {
	if bound, ok := f.Bound(); ok {
		if isRuleScalar(bound) {
			return bound, true
		}
		return nil, false
	}

	switch f.Value.(type) {
	case string, float64, int64, uint64, bool:
	default:
		return nil, false
	}

	if typ := f.Type(); typ != nil && typ.Kind() != reflect.Interface {
		if coerced, ok := coerceRuleScalar(f, typ); ok {
			return coerced, true
		}
	}

	return f.Value, true
}

func isRuleScalar(value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case time.Time, driver.Valuer, encoding.TextMarshaler:
		return true
	}

	switch reflect.ValueOf(value).Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}

	return false
}

func coerceRuleScalar(f validation.Field, typ reflect.Type) (any, bool) {
	switch typ {
	case reflect.TypeFor[time.Time]():
		if text, ok := f.Value.(string); ok {
			if parsed, ok := datetime.Time(text); ok {
				return parsed, true
			}
		}
		return nil, false
	case reflect.TypeFor[date.Date]():
		if text, ok := f.Value.(string); ok {
			if parsed, ok := datetime.Date(text); ok {
				return date.Of(parsed), true
			}
		}
		return nil, false
	case reflect.TypeFor[numeric.Decimal]():
		if parsed, err := numeric.Parse(strings.TrimSpace(f.NumberText())); err == nil {
			return parsed, true
		}
		return nil, false
	}

	switch typ.Kind() {
	case reflect.Bool:
		switch v := f.Value.(type) {
		case bool:
			return v, true
		case float64:
			return v == 1, v == 0 || v == 1
		case int64:
			return v == 1, v == 0 || v == 1
		case string:
			switch strings.ToLower(v) {
			case "1", "true", "on", "yes":
				return true, true
			case "0", "false", "off", "no", "":
				return false, true
			}
		}
		return nil, false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		switch v := f.Value.(type) {
		case int64:
			return v, true
		case float64:
			if v == float64(int64(v)) && v >= -1<<63 && v < 1<<63 {
				return int64(v), true
			}
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n, true
			}
		}
		return nil, false
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		switch v := f.Value.(type) {
		case uint64:
			return v, true
		case int64:
			if v >= 0 {
				return uint64(v), true
			}
		case float64:
			if v >= 0 && v == float64(uint64(v)) && v < float64(uint64(1)<<63)*2 {
				return uint64(v), true
			}
		case string:
			text := strings.TrimPrefix(strings.TrimSpace(v), "+")
			if n, err := strconv.ParseUint(text, 10, 64); err == nil {
				return n, true
			}
		}
		return nil, false
	case reflect.Float32, reflect.Float64:
		return f.Number()
	}

	return nil, false
}

func ruleSchema[T any](name string) *schema {
	s := schemaOf[T]()
	if s.join != nil {
		panic(fmt.Sprintf("model: %s[%s] requires a model type, not a join-row wrapper", name, reflect.TypeFor[T]()))
	}

	return s
}

func resolveRuleColumn(s *schema, name string, column []string) string {
	switch len(column) {
	case 0:
		return ""
	case 1:
		s.field(column[0])

		return column[0]
	default:
		panic(fmt.Sprintf("model: %s[%s] accepts at most one column name, got %d", name, s.name, len(column)))
	}
}

func inferRuleColumn(s *schema, path string) string {
	col := path
	if i := strings.LastIndexByte(col, '.'); i >= 0 {
		col = col[i+1:]
	}
	if _, ok := s.lookup(col); !ok {
		columns := make([]string, len(s.fields))
		for i, f := range s.fields {
			columns[i] = f.Column
		}
		panic(fmt.Sprintf("model: Unique[%s]() inferred column %q from field %q, but %s has no such column (its columns are %s; pass the column name explicitly, as in model.Unique[%[1]s](\"column\"))", s.name, col, path, s.name, strings.Join(columns, ", ")))
	}

	return col
}
