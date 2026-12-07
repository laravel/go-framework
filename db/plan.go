package db

import (
	"slices"
	"strings"
)

// Plan describes a select query as data: the table, the columns, the
// conditions, the order, and the window of rows. It's what a query reads
// before Laravel writes it as SQL, for code that runs queries some other way,
// such as against a document store or an HTTP API, or that inspects them.
//
// A Plan describes what the query builder can name. A condition written as
// SQL, such as one from [Query.WhereRaw], is a [ConditionRaw], and the parts
// of a query that a Plan doesn't describe, such as joins, are listed in
// Unplanned, so code that can't run them can refuse the query.
type Plan struct {
	// Table is the table the query reads, as Table names it, which may
	// include an alias, as in "users as u".
	Table string
	// Columns are the columns that Select names, or nil for every column.
	Columns []string
	// Distinct reports whether the query reads only distinct rows.
	Distinct bool
	// Where are the query's conditions, which a row must pass.
	Where []Condition
	// Orders sort the rows, first to last.
	Orders []Sort
	// Limit is the most rows to read, or nil for every row.
	Limit *int
	// Offset is how many rows to skip.
	Offset int
	// Unplanned names the parts of the query that the Plan doesn't
	// describe, such as "join" or "group by", or is empty when the Plan
	// describes the whole query.
	Unplanned []string

	// Aggregate is the aggregate that the query computes over its rows, as
	// Sum does, or nil for a query that reads rows. A [Source] receives it
	// in Select, whose one row holds the aggregate's value.
	Aggregate *Aggregate

	// SQL and Args are the statement the query runs, in the connection's
	// dialect, with ? placeholders. A [Source] receives them with the plan,
	// so it can run what the plan doesn't describe, such as a join, against
	// an engine of its own. Query.Plan leaves them empty.
	SQL  string
	Args []any
}

// Aggregate is an aggregate function of a [Plan].
type Aggregate struct {
	// Function is count, sum, avg, min, or max.
	Function string
	// Column is the column the function reads, or "" for count(*).
	Column string
	// Distinct reports whether the function reads distinct values, as
	// CountDistinct does.
	Distinct bool
}

// ConditionKind is the kind of a [Condition].
type ConditionKind int

const (
	// ConditionRaw is a condition written as SQL, such as one from
	// [Query.WhereRaw] or one that compares with a subquery, which a Plan
	// can't describe.
	ConditionRaw ConditionKind = iota
	// ConditionCompare compares Column with Value using Operator, as
	// [Query.Where] does.
	ConditionCompare
	// ConditionIn matches Column against Values, with Operator "in" or
	// "not in", as [Query.WhereIn] does.
	ConditionIn
	// ConditionNull matches a NULL Column, with Operator "is null" or "is
	// not null", as [Query.WhereNull] does. A comparison with nil, as in
	// Where("deleted_at", "=", nil), is a ConditionNull too.
	ConditionNull
	// ConditionGroup holds the conditions of Group in parentheses, as
	// [Query.WhereGroup] and [Query.Scope] write them.
	ConditionGroup
	// ConditionLike matches Column against the LIKE pattern in Value, with
	// Operator "like" or "not like", as [Query.WhereLike] does.
	// CaseSensitive reports whether it distinguishes case.
	ConditionLike
	// ConditionBetween matches Column between the two Values, inclusive,
	// with Operator "between", as [Query.WhereBetween] does.
	ConditionBetween
)

// Condition is a condition of a [Plan].
type Condition struct {
	// Or reports whether the condition joins the conditions before it with
	// OR rather than AND.
	Or bool
	// Kind is the kind of condition.
	Kind ConditionKind
	// Column is the column that a comparison, in, or null condition tests,
	// as the query names it, which may include a table or a JSON path.
	Column string
	// Operator is the operator, such as "=", "in", or "is null".
	Operator string
	// Value is what a ConditionCompare compares Column with.
	Value any
	// Values are what a ConditionIn matches Column against.
	Values []any
	// Group are the conditions of a ConditionGroup.
	Group []Condition
	// CaseSensitive reports whether a ConditionLike distinguishes case.
	CaseSensitive bool
}

// Sort is an order of a [Plan].
type Sort struct {
	// Column is the column the rows sort by.
	Column string
	// Desc reports whether the rows sort from the highest value down.
	Desc bool
}

// Plan returns the query as data, without writing its SQL. It returns the
// error that building the query met, such as an unknown operator.
func (q *Query) Plan() (Plan, error) {
	if q.err != nil {
		return Plan{}, q.err
	}

	plan := Plan{
		Table:    q.table,
		Distinct: q.distinct,
		Where:    planConditions(q.wheres),
		Offset:   q.offset,
	}
	if q.hasLimit {
		limit := q.limit
		plan.Limit = &limit
	}

	unplanned := func(part string) { plan.Unplanned = append(plan.Unplanned, part) }
	for _, column := range q.columns {
		if column.sql != nil {
			unplanned("raw select")
			break
		}
		plan.Columns = append(plan.Columns, column.name)
	}
	for _, o := range q.orders {
		if o.column == "" {
			unplanned("raw order")
			break
		}
		plan.Orders = append(plan.Orders, Sort{Column: o.column, Desc: o.desc})
	}
	if q.from != nil {
		unplanned("from subquery")
	}
	if len(q.joins) > 0 {
		unplanned("join")
	}
	if len(q.groups) > 0 {
		unplanned("group by")
	}
	if len(q.havings) > 0 {
		unplanned("having")
	}
	if q.limitPer != "" && (q.hasLimit || q.offset > 0) {
		unplanned("limit per group")
	}
	if q.lock != "" {
		unplanned("lock")
	}
	if len(q.unions) > 0 {
		unplanned("union")
	}

	return plan, nil
}

func planConditions(conditions []condition) []Condition {
	if len(conditions) == 0 {
		return nil
	}

	out := make([]Condition, len(conditions))
	for i, c := range conditions {
		out[i] = planCondition(c)
	}

	return out
}

func planCondition(c condition) Condition {
	planned := Condition{Or: c.boolean == "or", Column: c.column, Operator: c.op}
	switch c.kind {
	case condCompare:
		if !plain(c.value) {
			return Condition{Or: planned.Or, Kind: ConditionRaw}
		}
		if isNilValue(c.value) {
			switch c.op {
			case "=":
				planned.Kind, planned.Operator = ConditionNull, "is null"
				return planned
			case "<>", "!=":
				planned.Kind, planned.Operator = ConditionNull, "is not null"
				return planned
			}
		}
		planned.Kind, planned.Value = ConditionCompare, c.value
	case condIn:
		for _, value := range c.values {
			if !plain(value) {
				return Condition{Or: planned.Or, Kind: ConditionRaw}
			}
		}
		planned.Kind, planned.Values = ConditionIn, slices.Clone(c.values)
	case condNull:
		planned.Kind = ConditionNull
	case condGroup:
		planned.Kind, planned.Group = ConditionGroup, planConditions(c.group)
	case condLike:
		planned.Kind, planned.Value, planned.CaseSensitive = ConditionLike, c.value, c.caseSensitive
	case condBetween:
		for _, value := range c.values {
			if !plain(value) {
				return Condition{Or: planned.Or, Kind: ConditionRaw}
			}
		}
		planned.Kind, planned.Values = ConditionBetween, slices.Clone(c.values)
	default:
		return Condition{Or: planned.Or, Kind: ConditionRaw}
	}

	return planned
}

// plain reports whether value is a value rather than SQL: not an [Expr], a
// subquery, or a vector.
func plain(value any) bool {
	switch value.(type) {
	case Expr, *Query, Vector:
		return false
	}

	return true
}

// aggregateOf returns the aggregate that format, as aggregate takes it,
// computes over column.
func aggregateOf(format, column string) *Aggregate {
	switch format {
	case "count(*)":
		return &Aggregate{Function: "count"}
	case "count(distinct %s)":
		return &Aggregate{Function: "count", Column: column, Distinct: true}
	case "coalesce(sum(%s), 0)":
		return &Aggregate{Function: "sum", Column: column}
	}
	function, _, _ := strings.Cut(format, "(")

	return &Aggregate{Function: function, Column: column}
}
