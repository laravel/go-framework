package rule

import (
	"context"
	"database/sql/driver"
	"encoding"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/internal/datetime"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

// Unique fails when table already contains a row whose column matches the
// field's value, such as an email address that is already registered:
//
//	rule.Field(&f.Email, rule.Required, rule.Email, rule.Unique("users", "email"))
//
// For tables backed by a model, use [go.laravel.com/model.Unique] instead.
//
// The query runs against the database connection attached to the validation
// context (which r.Validate sets to the request). Comparisons use the column's
// database collation, so a case-insensitive MySQL column treats
// "Taylor@example.com" and "taylor@example.com" as equal, while PostgreSQL
// compares strings strictly by default.
//
// Because Unique checks the table before the handler writes to it, two
// concurrent requests with the same value can both pass validation. Back the
// column with a unique index and translate constraint violations with
// [db.IsUniqueViolation]:
//
//	_, err := db.Table("users").InsertGetID(r, db.Values{"email": form.Email})
//	if db.IsUniqueViolation(err) {
//		return web.Invalid("email", "The email has already been taken.")
//	}
func Unique(table, column string) UniqueRule {
	return UniqueRule{lookup: lookup{table: table, column: column}}
}

// UniqueRule is the [validation.Rule] returned by [Unique].
type UniqueRule struct {
	lookup
	ignore any
}

// Ignore excludes the row whose id column equals id from the uniqueness check,
// such as allowing a user to save their profile without changing their own
// email address:
//
//	rule.Field(&f.Email, rule.Required, rule.Email, rule.Unique("users", "email").Ignore(user.ID))
func (u UniqueRule) Ignore(id any) UniqueRule {
	u.ignore = id

	return u
}

// Where restricts the uniqueness check to rows where column equals value, or
// where column is NULL when value is nil:
//
//	rule.Unique("members", "email").Where("team_id", teamID)
func (u UniqueRule) Where(column string, value any) UniqueRule {
	u.lookup = u.where(column, value)

	return u
}

// WhereGroup restricts the uniqueness check to rows matching the grouped query
// conditions built by filter, for predicates that [UniqueRule.Where] cannot
// express:
//
//	rule.Unique("members", "email").WhereGroup(func(q *db.Query) *db.Query {
//		return q.Where("role", "<>", "guest").OrWhereNull("left_at")
//	})
//
// Conditions are wrapped in parentheses so OrWhere clauses stay scoped to the
// group.
func (u UniqueRule) WhereGroup(filter func(q *db.Query) *db.Query) UniqueRule {
	u.lookup = u.whereGroup(filter)

	return u
}

// Message returns a copy of u that reports text when validation fails.
func (u UniqueRule) Message(text string) UniqueRule {
	u.message = text

	return u
}

// Validate queries the database and returns a [validation.Failure] if a
// matching row already exists, or any database query error.
func (u UniqueRule) Validate(ctx context.Context, f validation.Field) error {
	l := u.lookup
	if u.ignore != nil {
		l = l.whereGroup(func(q *db.Query) *db.Query { return q.Where("id", "<>", u.ignore) })
	}

	return l.check(ctx, f, "unique", true)
}

// Exists requires table to contain a row whose column matches the field's
// value, such as confirming a chosen team exists:
//
//	rule.Field(&f.TeamID, rule.Required, rule.Exists("teams", "id"))
//
// For tables backed by a model, use [go.laravel.com/model.Exists] instead.
//
// When validating elements of a list with [Each], Exists runs one query per
// item. Pair it with [Max] to bound list length and [Bail] to stop after the
// first failure.
func Exists(table, column string) ExistsRule {
	return ExistsRule{lookup{table: table, column: column}}
}

// ExistsRule is the [validation.Rule] returned by [Exists].
type ExistsRule struct {
	lookup
}

// Where restricts the existence check to rows where column equals value, or
// where column is NULL when value is nil:
//
//	rule.Exists("categories", "id").Where("archived_at", nil)
func (e ExistsRule) Where(column string, value any) ExistsRule {
	e.lookup = e.where(column, value)

	return e
}

// WhereGroup restricts the existence check to rows matching the grouped query
// conditions built by filter, for predicates that [ExistsRule.Where] cannot
// express:
//
//	rule.Exists("categories", "id").WhereGroup(func(q *db.Query) *db.Query {
//		return q.Where("visibility", "=", "public").OrWhere("owner_id", "=", userID)
//	})
//
// Conditions are wrapped in parentheses so OrWhere clauses stay scoped to the
// group.
func (e ExistsRule) WhereGroup(filter func(q *db.Query) *db.Query) ExistsRule {
	e.lookup = e.whereGroup(filter)

	return e
}

// Message returns a copy of e that reports text when validation fails.
func (e ExistsRule) Message(text string) ExistsRule {
	e.message = text

	return e
}

// Validate queries the database and returns a [validation.Failure] if no
// matching row exists, or any database query error.
func (e ExistsRule) Validate(ctx context.Context, f validation.Field) error {
	return e.check(ctx, f, "exists", false)
}

// lookup is the query that Unique and Exists share.
type lookup struct {
	table, column string
	message       string
	filters       []func(q *db.Query) *db.Query
}

func (l lookup) where(column string, value any) lookup {
	return l.whereGroup(func(q *db.Query) *db.Query {
		if value == nil {
			return q.WhereNull(column)
		}

		return q.Where(column, "=", value)
	})
}

func (l lookup) whereGroup(filter func(q *db.Query) *db.Query) lookup {
	l.filters = append(slices.Clip(l.filters), filter)

	return l
}

// check fails the field with rule when a row whose column holds the field's
// value exists, or doesn't, as failIfFound says. A list, an object, or an
// upload has no value to compare with a column, so it always fails.
func (l lookup) check(ctx context.Context, f validation.Field, rule string, failIfFound bool) error {
	value, ok := queryValue(f)
	if !ok {
		return &validation.Failure{Rule: rule, Message: l.message}
	}

	q := db.Table(l.table).Where(l.column, "=", value)
	for _, filter := range l.filters {
		q = q.WhereGroup(filter)
	}
	found, err := q.Exists(ctx)
	if err != nil || found != failIfFound {
		return err
	}

	return &validation.Failure{Rule: rule, Message: l.message}
}

func queryValue(f validation.Field) (any, bool) {
	if bound, ok := f.Bound(); ok {
		if isDatabaseScalar(bound) {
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
		if coerced, ok := coerceQueryScalar(f, typ); ok {
			return coerced, true
		}
	}

	return f.Value, true
}

func isDatabaseScalar(value any) bool {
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

func coerceQueryScalar(f validation.Field, typ reflect.Type) (any, bool) {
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
	case decimalType:
		if parsed, err := numeric.Parse(strings.TrimSpace(f.NumberText())); err == nil {
			return parsed, true
		}
		return nil, false
	}

	switch typ.Kind() {
	case reflect.Bool:
		return parseBoolValue(f.Value)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return parseIntValue(f.Value)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return parseUintValue(f.Value)
	case reflect.Float32, reflect.Float64:
		return f.Number()
	}

	return nil, false
}

func parseIntValue(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case float64:
		if v == float64(int64(v)) && v >= -1<<63 && v < 1<<63 {
			return int64(v), true
		}
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}

	return 0, false
}

func parseUintValue(value any) (uint64, bool) {
	switch v := value.(type) {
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
		text := strings.TrimSpace(v)
		text = strings.TrimPrefix(text, "+")
		n, err := strconv.ParseUint(text, 10, 64)
		return n, err == nil
	}

	return 0, false
}
