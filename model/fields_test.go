package model_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
	"go.laravel.com/model"
)

func assertSameQuery[M any](t *testing.T, ctx context.Context, typed, traditional *model.Builder[M]) {
	t.Helper()
	gotSQL, gotArgs, err := typed.ToSQL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantSQL, wantArgs, err := traditional.ToSQL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotSQL != wantSQL || !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("typed query %s %v differs from %s %v", gotSQL, gotArgs, wantSQL, wantArgs)
	}
}

func TestTypedFieldsMatchStringQueries(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "postgres://127.0.0.1:1/laravel"}, postgres.Driver)
	if err != nil {
		t.Fatal(err)
	}
	ctx := conn.Context(t.Context())
	votes := model.NewNumericField[Post, int64]("votes")
	title := model.NewField[Post, string]("title")
	published := model.NewNullableField[Post, time.Time]("published_at")
	base := model.Query[Post]()
	typed := base.WhereExpr(votes.Ge(10), title.Ne("draft"), published.IsNotNull(), votes.In(10, 20)).
		LatestBy(published).Limit(10)
	traditional := base.WhereGe("votes", int64(10)).WhereNe("title", "draft").
		WhereNotNull("published_at").WhereIn("votes", []int64{10, 20}).Latest("published_at").Limit(10)
	assertSameQuery(t, ctx, typed, traditional)
	baseSQL, baseArgs, err := base.ToSQL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	freshSQL, freshArgs, err := model.Query[Post]().ToSQL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if baseSQL != freshSQL || !reflect.DeepEqual(baseArgs, freshArgs) {
		t.Fatal("typed query mutated its original builder")
	}
}

func TestTypedFieldOperationsMatchStringClauses(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "postgres://127.0.0.1:1/laravel"}, postgres.Driver)
	if err != nil {
		t.Fatal(err)
	}
	ctx := conn.Context(t.Context())
	n := model.NewNumericField[Post, int64]("votes")
	s := model.NewField[Post, string]("title")
	text := model.NewStringField[Post, string]("title")
	d := model.NewNullableField[Post, time.Time]("published_at")
	created := model.NewDateTimeField[Post]("created_at")
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := model.Query[Post]()
	for name, test := range map[string]struct {
		typed, traditional *model.Builder[Post]
	}{
		"equal":             {base.WhereExpr(s.Eq("O'Reilly")), base.WhereEq("title", "O'Reilly")},
		"not":               {base.WhereExpr(s.Ne("draft")), base.WhereNe("title", "draft")},
		"like":              {base.WhereExpr(text.Like("O'%", true)), base.WhereLike("title", "O'%", true)},
		"not like":          {base.WhereExpr(text.NotLike("%draft%", false)), base.WhereNotLike("title", "%draft%", false)},
		"greater":           {base.WhereExpr(n.Gt(5)), base.WhereGt("votes", int64(5))},
		"ge":                {base.WhereExpr(n.Ge(5)), base.WhereGe("votes", int64(5))},
		"less":              {base.WhereExpr(n.Lt(5)), base.WhereLt("votes", int64(5))},
		"le":                {base.WhereExpr(n.Le(5)), base.WhereLe("votes", int64(5))},
		"range":             {base.WhereExpr(n.Between(1, 9)), base.WhereBetween("votes", int64(1), int64(9))},
		"in":                {base.WhereExpr(n.In(1, 2)), base.WhereIn("votes", []int64{1, 2})},
		"not in":            {base.WhereExpr(n.NotIn(1, 2)), base.WhereNotIn("votes", []int64{1, 2})},
		"null":              {base.WhereExpr(d.IsNull()), base.WhereNull("published_at")},
		"not null":          {base.WhereExpr(d.IsNotNull()), base.WhereNotNull("published_at")},
		"nullable equality": {base.WhereExpr(d.Eq(when)), base.WhereEq("published_at", when)},
		"time before":       {base.WhereExpr(created.Before(when)), base.WhereLt("created_at", when)},
		"time after":        {base.WhereExpr(created.After(when)), base.WhereGt("created_at", when)},
		"time range":        {base.WhereExpr(created.Between(when, when)), base.WhereBetween("created_at", when, when)},
		"ascending":         {base.OrderByField(n), base.OrderBy("votes")},
		"descending":        {base.OrderByDescField(n), base.OrderByDesc("votes")},
		"oldest":            {base.OldestBy(d), base.Oldest("published_at")},
	} {
		t.Run(name, func(t *testing.T) {
			assertSameQuery(t, ctx, test.typed, test.traditional)
		})
	}
}

func TestBooleanFieldMatchesStringClause(t *testing.T) {
	type article struct {
		ID     int64
		Active bool
	}
	conn, err := db.Open(db.Config{URL: "postgres://127.0.0.1:1/laravel"}, postgres.Driver)
	if err != nil {
		t.Fatal(err)
	}
	ctx := conn.Context(t.Context())
	active := model.NewBooleanField[article, bool]("active")
	for _, test := range []struct {
		predicate model.Predicate[article]
		value     bool
	}{{active.IsTrue(), true}, {active.IsFalse(), false}} {
		assertSameQuery(t, ctx, model.Query[article]().WhereExpr(test.predicate), model.Query[article]().WhereEq("active", test.value))
	}
}

func TestZeroPredicateNamesItself(t *testing.T) {
	defer func() {
		recovered := recover()
		message, _ := recovered.(string)
		if !strings.Contains(message, "model: ") || !strings.Contains(message, "zero Predicate") {
			t.Fatalf("panic = %v", recovered)
		}
	}()
	model.Query[Post]().WhereExpr(model.Predicate[Post]{})
}

func TestTypedFieldStillValidatesColumns(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("invalid column did not panic")
		}
	}()
	model.Query[Post]().WhereExpr(model.NewField[Post, string]("titel").Eq("value"))
}
