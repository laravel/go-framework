package rule

import (
	"context"
	"slices"

	"go.laravel.com/db"
	"go.laravel.com/validation"
)

// Unique fails when table already contains a row whose column matches the
// field's value, such as an email address that is already registered:
//
//	"email": {rule.Required, rule.Email, rule.Unique("users", "email")},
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
//	"email": {rule.Required, rule.Email, rule.Unique("users", "email").Ignore(user.ID)},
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

// Validate queries the database and returns a [validation.Failure] if a
// matching row already exists, or any database query error.
func (u UniqueRule) Validate(ctx context.Context, f validation.Field) error {
	q, ok := u.query(f)
	if !ok {
		return &validation.Failure{Rule: "unique"}
	}
	if u.ignore != nil {
		q = q.Where("id", "<>", u.ignore)
	}
	taken, err := q.Exists(ctx)
	if err != nil || !taken {
		return err
	}

	return &validation.Failure{Rule: "unique"}
}

// Exists requires table to contain a row whose column matches the field's
// value, such as confirming a chosen team exists:
//
//	"team_id": {rule.Required, rule.Exists("teams", "id")},
//
// When validating elements of a list (such as "tag_ids.*"), Exists runs one
// query per item. Pair it with [Max] to bound list length and [Bail] to stop
// after the first failure.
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

// Validate queries the database and returns a [validation.Failure] if no
// matching row exists, or any database query error.
func (e ExistsRule) Validate(ctx context.Context, f validation.Field) error {
	q, ok := e.query(f)
	if !ok {
		return &validation.Failure{Rule: "exists"}
	}
	found, err := q.Exists(ctx)
	if err != nil || found {
		return err
	}

	return &validation.Failure{Rule: "exists"}
}

// lookup is the query that Unique and Exists share.
type lookup struct {
	table, column string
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

// query returns the query for the rows whose column holds the field's value.
// It reports false for a list, an object, or an upload, which have no value
// to compare with a column.
func (l lookup) query(f validation.Field) (*db.Query, bool) {
	switch f.Value.(type) {
	case string, float64, int64, bool:
	default:
		return nil, false
	}

	q := db.Table(l.table).Where(l.column, "=", f.Value)
	for _, filter := range l.filters {
		q = q.WhereGroup(filter)
	}

	return q, true
}
