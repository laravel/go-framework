package model_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
)

func TestFreshReadsTheRowIntoANewModel(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		hello := find(t, conn, "hello")
		if _, err := model.Query[Post]().Where("slug", "=", "hello").Update(ctx, db.Values{"title": "Changed"}); err != nil {
			t.Fatal(err)
		}

		fresh, err := model.Fresh(ctx, &hello)
		if err != nil || fresh.Title != "Changed" || hello.Title != "Hello" {
			t.Errorf("Fresh returned %q (%v) and left %q, want Changed and Hello", fresh.Title, err, hello.Title)
		}

		if err := model.Delete(ctx, &hello); err != nil {
			t.Fatal(err)
		}
		if _, err := model.Fresh(ctx, &hello); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("Fresh of a deleted post returned %v, want not found", err)
		}
	})
}

func TestRefreshReloadsTheRelationshipsTheModelHolds(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		taylor, err := model.Query[User]().With("articles").Find(ctx, b.taylor.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := model.Create(ctx, &Article{UserID: taylor.ID, AuthorEmail: taylor.Email, Title: "Third", Votes: 1}); err != nil {
			t.Fatal(err)
		}

		if err := model.Refresh(ctx, &taylor); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Hello", "Second", "Third"}, names(taylor.Articles, articleTitle)); diff != "" {
			t.Errorf("Refresh's articles differ (-want +got):\n%s", diff)
		}
		// A relationship the model didn't hold stays unloaded.
		if taylor.Profile != nil {
			t.Errorf("Refresh loaded the profile, which the model didn't hold: %+v", taylor.Profile)
		}
	})
}

func TestDestroyDeletesEachModelWithItsHooksAndEvents(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		var heard []string
		ctx := listening(conn.Context(t.Context()), &heard)
		hello, draft := find(t, conn, "hello"), find(t, conn, "draft")

		deleted, err := model.Destroy[Post](ctx, hello.ID, draft.ID, int64(9999))
		if err != nil || deleted != 2 {
			t.Fatalf("Destroy deleted %d (%v), want 2", deleted, err)
		}
		left, err := model.Query[Post]().Pluck[string](ctx, "slug")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"popular"}, left); diff != "" {
			t.Errorf("the posts left differ (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{"deleted Hello", "deleted Draft"}, heard); diff != "" {
			t.Errorf("Destroy's events differ (-want +got):\n%s", diff)
		}

		// A Deleting hook that refuses rolls back every delete.
		locked := Story{Title: "Locked", Status: "locked"}
		other := Story{Title: "Other"}
		for _, s := range []*Story{&locked, &other} {
			if err := model.Create(event.Muted(ctx), s); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := model.Destroy[Story](ctx, other.ID, locked.ID); err == nil {
			t.Error("Destroy deleted a locked story")
		}
		if n, _ := model.Query[Story]().WhereIn("id", []int64{other.ID, locked.ID}).Count(ctx); n != 2 {
			t.Errorf("after a refused Destroy, %d of the 2 stories are left, want both", n)
		}
	})
}

func TestKeysReturnsTheModelsIDsInOrder(t *testing.T) {
	posts := []Post{{ID: 3}, {ID: 1}, {ID: 2}}
	if diff := cmp.Diff([]any{int64(3), int64(1), int64(2)}, model.Keys(posts)); diff != "" {
		t.Errorf("Keys differ (-want +got):\n%s", diff)
	}
}
