package db_test

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
)

func plan(t *testing.T, q *db.Query) db.Plan {
	t.Helper()

	got, err := q.Plan()
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func TestPlanDescribesConditionsOrdersAndWindow(t *testing.T) {
	q := db.Table("posts").
		Select("id", "title").
		WhereEq("status", "published").
		Where("votes", ">", 10).
		WhereIn("category_id", []int{1, 2}).
		WhereNotNull("published_at").
		OrderByDesc("created_at").
		OrderBy("id").
		Limit(15).
		Offset(30)

	limit := 15
	want := db.Plan{
		Table:   "posts",
		Columns: []string{"id", "title"},
		Where: []db.Condition{
			{Kind: db.ConditionCompare, Column: "status", Operator: "=", Value: "published"},
			{Kind: db.ConditionCompare, Column: "votes", Operator: ">", Value: 10},
			{Kind: db.ConditionIn, Column: "category_id", Operator: "in", Values: []any{1, 2}},
			{Kind: db.ConditionNull, Column: "published_at", Operator: "is not null"},
		},
		Orders: []db.Sort{{Column: "created_at", Desc: true}, {Column: "id"}},
		Limit:  &limit,
		Offset: 30,
	}
	if diff := cmp.Diff(want, plan(t, q)); diff != "" {
		t.Errorf("Plan() mismatch (-want +got):\n%s", diff)
	}
}

func TestPlanKeepsGroupsAndOr(t *testing.T) {
	q := db.Table("users").
		WhereEq("active", true).
		WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereEq("role", "admin").OrWhere("votes", ">", 100)
		})

	want := []db.Condition{
		{Kind: db.ConditionCompare, Column: "active", Operator: "=", Value: true},
		{Kind: db.ConditionGroup, Group: []db.Condition{
			{Kind: db.ConditionCompare, Column: "role", Operator: "=", Value: "admin"},
			{Or: true, Kind: db.ConditionCompare, Column: "votes", Operator: ">", Value: 100},
		}},
	}
	if diff := cmp.Diff(want, plan(t, q).Where); diff != "" {
		t.Errorf("Plan().Where mismatch (-want +got):\n%s", diff)
	}
}

func TestPlanGroupsWhatAScopeAdds(t *testing.T) {
	q := db.Table("posts").Scope(func(q *db.Query) *db.Query {
		return q.WhereEq("title", "Draft").OrWhereEq("votes", 99)
	}).WhereNull("deleted_at")

	want := []db.Condition{
		{Kind: db.ConditionGroup, Group: []db.Condition{
			{Kind: db.ConditionCompare, Column: "title", Operator: "=", Value: "Draft"},
			{Or: true, Kind: db.ConditionCompare, Column: "votes", Operator: "=", Value: 99},
		}},
		{Kind: db.ConditionNull, Column: "deleted_at", Operator: "is null"},
	}
	if diff := cmp.Diff(want, plan(t, q).Where); diff != "" {
		t.Errorf("Plan().Where mismatch (-want +got):\n%s", diff)
	}
}

func TestPlanReadsAComparisonWithNilAsNull(t *testing.T) {
	q := db.Table("posts").Where("deleted_at", "=", nil).Where("archived_at", "!=", nil)

	want := []db.Condition{
		{Kind: db.ConditionNull, Column: "deleted_at", Operator: "is null"},
		{Kind: db.ConditionNull, Column: "archived_at", Operator: "is not null"},
	}
	if diff := cmp.Diff(want, plan(t, q).Where); diff != "" {
		t.Errorf("Plan().Where mismatch (-want +got):\n%s", diff)
	}
}

func TestPlanMarksSQLItCantDescribe(t *testing.T) {
	q := db.Table("posts").
		WhereRaw("lower(title) = ?", "x").
		Where("votes", ">", db.Raw("? * 2", 5)).
		WhereIn("user_id", db.Table("users").Select("id")).
		OrWhereRaw("votes = 0").
		Join("users", "users.id", "=", "posts.user_id").
		GroupBy("user_id").
		OrderByRaw("random()")

	got := plan(t, q)
	want := []db.Condition{
		{Kind: db.ConditionRaw},
		{Kind: db.ConditionRaw},
		{Kind: db.ConditionRaw},
		{Or: true, Kind: db.ConditionRaw},
	}
	if diff := cmp.Diff(want, got.Where); diff != "" {
		t.Errorf("Plan().Where mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"raw order", "join", "group by"}, got.Unplanned); diff != "" {
		t.Errorf("Plan().Unplanned mismatch (-want +got):\n%s", diff)
	}
}

func TestPlanDescribesTheWholeQueryWhenNothingIsUnplanned(t *testing.T) {
	got := plan(t, db.Table("posts").WhereEq("id", 1))
	if got.Unplanned != nil || got.Limit != nil || got.Columns != nil {
		t.Errorf("Plan() = %+v, want no unplanned parts, limit, or columns", got)
	}
}

func TestPlanReturnsTheErrorBuildingTheQueryMet(t *testing.T) {
	if _, err := db.Table("posts").Where("votes", "=>", 1).Plan(); err == nil {
		t.Fatal("Plan() returned no error for an unknown operator")
	}
}

func TestPlanCopiesInValues(t *testing.T) {
	q := db.Table("posts").WhereIn("id", []int{1, 2})
	got := plan(t, q)
	got.Where[0].Values[0] = 99

	if again := plan(t, q); again.Where[0].Values[0] != 1 {
		t.Errorf("changing a Plan's values changed the query's: %v", again.Where[0].Values)
	}
}

func TestPlanIgnoresALimitPerGroupWithoutALimit(t *testing.T) {
	q := db.Table("posts").WhereIn("user_id", []int{1, 2}).LimitPer("user_id")
	if got := plan(t, q).Unplanned; got != nil {
		t.Errorf("Plan().Unplanned = %v, want nothing: a limit per group without a limit reads every row", got)
	}
	if got := plan(t, q.Limit(2)).Unplanned; !slices.Equal(got, []string{"limit per group"}) {
		t.Errorf("Plan().Unplanned with a limit = %v, want the limit per group", got)
	}
}

func TestPlanDescribesLikeAndBetween(t *testing.T) {
	q := db.Table("posts").WhereLike("title", "%go%", false).OrWhereNotLike("code", "A_", true).WhereBetween("votes", 1, 10)

	want := []db.Condition{
		{Kind: db.ConditionLike, Column: "title", Operator: "like", Value: "%go%"},
		{Or: true, Kind: db.ConditionLike, Column: "code", Operator: "not like", Value: "A_", CaseSensitive: true},
		{Kind: db.ConditionBetween, Column: "votes", Operator: "between", Values: []any{1, 10}},
	}
	if diff := cmp.Diff(want, plan(t, q).Where); diff != "" {
		t.Errorf("Plan().Where mismatch (-want +got):\n%s", diff)
	}
}
