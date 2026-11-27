package db_test

import (
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/validation"
)

func TestWhereComparisonShorthands(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		posts := db.Table("dbtest_posts").On(conn)

		if got := titles(t, posts.WhereEq("votes", 12)); !slices.Equal(got, []string{"Hello"}) {
			t.Errorf("WhereEq returned %v, want [Hello]", got)
		}
		if got := titles(t, posts.WhereNe("votes", 12).OrderBy("votes")); !slices.Equal(got, []string{"Popular", "Draft"}) {
			t.Errorf("WhereNe returned %v, want [Popular Draft]", got)
		}
		if got := titles(t, posts.WhereGt("votes", 99)); !slices.Equal(got, []string{"Draft"}) {
			t.Errorf("WhereGt returned %v, want [Draft]", got)
		}
		if got := titles(t, posts.WhereGe("votes", 99).OrderBy("votes")); !slices.Equal(got, []string{"Popular", "Draft"}) {
			t.Errorf("WhereGe returned %v, want [Popular Draft]", got)
		}
		if got := titles(t, posts.WhereLt("votes", 99)); !slices.Equal(got, []string{"Hello"}) {
			t.Errorf("WhereLt returned %v, want [Hello]", got)
		}
		if got := titles(t, posts.WhereLe("votes", 99).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Popular"}) {
			t.Errorf("WhereLe returned %v, want [Hello Popular]", got)
		}
		if got := titles(t, posts.WhereEq("votes", 12).OrWhereEq("votes", 500).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereEq returned %v, want [Hello Draft]", got)
		}
		if got := titles(t, posts.WhereLt("votes", 20).OrWhereGt("votes", 200).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereGt returned %v, want [Hello Draft]", got)
		}
		if got := titles(t, posts.WhereLe("votes", 12).OrWhereGe("votes", 500).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereGe returned %v, want [Hello Draft]", got)
		}
		if got := titles(t, posts.WhereEq("votes", 500).OrWhereLt("votes", 20).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereLt returned %v, want [Hello Draft]", got)
		}
		if got := titles(t, posts.WhereEq("votes", 500).OrWhereLe("votes", 12).OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereLe returned %v, want [Hello Draft]", got)
		}
		if got := titles(t, posts.WhereEq("votes", 12).OrWhereNe("title", "Popular").OrderBy("votes")); !slices.Equal(got, []string{"Hello", "Draft"}) {
			t.Errorf("OrWhereNe returned %v, want [Hello Draft]", got)
		}
	})
}

func TestSometimesValuesAreUnwrappedAndOmittedInDBWrites(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		posts := db.Table("dbtest_posts").On(conn)

		// All absent Sometimes values -> no-op Update.
		changed, err := posts.WhereEq("title", "Hello").Update(ctx, db.Values{
			"title": validation.Sometimes[string]{},
			"votes": validation.Sometimes[int]{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if changed != 0 {
			t.Fatalf("empty update changed %d rows, want 0", changed)
		}

		// Mix of present and absent Sometimes values -> only present column changes.
		_, err = posts.WhereEq("title", "Hello").Update(ctx, db.Values{
			"title": validation.Sometimes[string]{Value: "Updated", Present: true},
			"votes": validation.Sometimes[int]{Value: 999, Present: false},
		})
		if err != nil {
			t.Fatal(err)
		}

		votes, err := posts.WhereEq("title", "Updated").Value[int](ctx, "votes")
		if err != nil {
			t.Fatal(err)
		}
		if votes != 12 {
			t.Errorf("votes = %d, want 12 (absent Sometimes should not have written)", votes)
		}

		// Insert omits absent Sometimes columns cleanly.
		err = posts.Insert(ctx, db.Values{
			"user_id": 1,
			"title":   validation.Sometimes[string]{Value: "Inserted", Present: true},
			"votes":   validation.Sometimes[int]{Value: 7, Present: true},
			"body":    validation.Sometimes[string]{Present: false},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := posts.WhereEq("title", "Inserted").Value[int](ctx, "votes"); err != nil || got != 7 {
			t.Errorf("inserted row votes = %d (%v), want 7", got, err)
		}
	})
}

func TestNewJSONInfersType(t *testing.T) {
	j := db.NewJSON([]string{"go", "laravel"})
	if !slices.Equal(j.V, []string{"go", "laravel"}) {
		t.Fatalf("NewJSON V = %v, want [go laravel]", j.V)
	}
}
