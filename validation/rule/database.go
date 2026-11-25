package rule

import (
	"context"
	"slices"

	"go.laravel.com/db"
	"go.laravel.com/validation"
)

// Unique fails when a row of table already has the field's value in
// column, such as an email address that's taken:
//
//	"email": {rule.Required, rule.Email, rule.Unique("users", "email")},
//
// The rule queries the connection of the context it validates with, which
// r.Validate sets to the request. The comparison follows the column's
// collation, so a MySQL column that ignores case finds Taylor@example.com in
// a row that holds taylor@example.com, while PostgreSQL compares text
// exactly.
//
// Unique reads the table before the handler writes to it, so two requests
// with one email address that arrive at the same moment may both pass. A
// unique index on the column refuses the second write, and
// [db.IsUniqueViolation] answers it as a validation error:
//
//	_, err := db.Table("users").InsertGetID(r, db.Values{"email": form.Email})
//	if db.IsUniqueViolation(err) {
//		return web.Invalid("email", "The email has already been taken.")
//	}
func Unique(table, column string) UniqueRule {
	return UniqueRule{lookup: lookup{table: table, column: column}}
}

// A UniqueRule is the rule that [Unique] returns.
type UniqueRule struct {
	lookup
	ignore any
}

// Ignore returns the rule without the row whose id column is id, such as
// the user whose profile is being updated, so their own email address
// isn't taken:
//
//	"email": {rule.Required, rule.Email, rule.Unique("users", "email").Ignore(user.ID)},
func (u UniqueRule) Ignore(id any) UniqueRule {
	u.ignore = id

	return u
}

// Where returns the rule that looks only at the rows whose column holds
// value, such as the members of one team, or the rows whose column is null
// when value is nil:
//
//	rule.Unique("members", "email").Where("team_id", teamID)
func (u UniqueRule) Where(column string, value any) UniqueRule {
	u.lookup = u.where(column, value)

	return u
}

// WhereGroup returns the rule that looks only at the rows that filter's
// conditions match, for conditions that [UniqueRule.Where] can't express:
//
//	rule.Unique("members", "email").WhereGroup(func(q *db.Query) *db.Query {
//		return q.Where("role", "<>", "guest").OrWhereNull("left_at")
//	})
//
// The conditions are grouped in parentheses, so an OrWhere stays inside them.
func (u UniqueRule) WhereGroup(filter func(q *db.Query) *db.Query) UniqueRule {
	u.lookup = u.whereGroup(filter)

	return u
}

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

// Exists fails unless a row of table has the field's value in column, such
// as a team the user picked:
//
//	"team_id": {rule.Required, rule.Exists("teams", "id")},
//
// To check each item of a list, give the rule to the items, as in
// "tag_ids.*". That runs one query for each item, so limit the list with
// [Max] and stop at its first failure with [Bail].
func Exists(table, column string) ExistsRule {
	return ExistsRule{lookup{table: table, column: column}}
}

// An ExistsRule is the rule that [Exists] returns.
type ExistsRule struct {
	lookup
}

// Where returns the rule that looks only at the rows whose column holds
// value, or the rows whose column is null when value is nil, such as
// categories that aren't archived:
//
//	rule.Exists("categories", "id").Where("archived_at", nil)
func (e ExistsRule) Where(column string, value any) ExistsRule {
	e.lookup = e.where(column, value)

	return e
}

// WhereGroup returns the rule that looks only at the rows that filter's
// conditions match, for conditions that [ExistsRule.Where] can't express:
//
//	rule.Exists("categories", "id").WhereGroup(func(q *db.Query) *db.Query {
//		return q.Where("visibility", "=", "public").OrWhere("owner_id", "=", userID)
//	})
//
// The conditions are grouped in parentheses, so an OrWhere stays inside them.
func (e ExistsRule) WhereGroup(filter func(q *db.Query) *db.Query) ExistsRule {
	e.lookup = e.whereGroup(filter)

	return e
}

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
