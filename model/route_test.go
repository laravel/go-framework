package model_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

// request is a route's request, with its parameters.
type request struct {
	context.Context
	params map[string]string
}

func (r request) PathValue(name string) string { return r.params[name] }

// SluggedPost is a post whose route key is its slug.
type SluggedPost struct {
	ID    int64
	Title string
	Slug  string
	Votes int64
}

func (SluggedPost) TableName() string    { return "modeltest_posts" }
func (SluggedPost) RouteKeyName() string { return "slug" }

func TestFromRouteFindsTheModelByItsRouteKey(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		hello := find(t, conn, "hello")

		byID, err := model.FromRoute[Post](request{ctx, map[string]string{"post": "1"}}, "post")
		if err != nil || byID.ID != 1 {
			t.Errorf("FromRoute by ID found %+v (%v), want post 1", byID, err)
		}

		bySlug, err := model.FromRoute[SluggedPost](request{ctx, map[string]string{"post": "hello"}}, "post")
		if err != nil || bySlug.ID != hello.ID {
			t.Errorf("FromRoute by RouteKeyName found %+v (%v), want Hello", bySlug, err)
		}
		// The slug of a model with a RouteKeyName is its route key, so its
		// ID doesn't find it.
		if _, err := model.FromRoute[SluggedPost](request{ctx, map[string]string{"post": "1"}}, "post"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRoute by an ID of a slugged post returned %v, want not found", err)
		}

		// FromRouteBy picks another column for one route, and parses the
		// parameter to the column's type.
		byVotes, err := model.FromRouteBy[Post](request{ctx, map[string]string{"votes": "99"}}, "votes", "votes")
		if err != nil || byVotes.Title != "Popular" {
			t.Errorf("FromRouteBy votes found %+v (%v), want Popular", byVotes, err)
		}
		if _, err := model.FromRouteBy[Post](request{ctx, map[string]string{"votes": "many"}}, "votes", "votes"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteBy with an unparsable integer returned %v, want not found", err)
		}

		// A builder's clauses apply, so a public route finds only published
		// posts.
		drafts := request{ctx, map[string]string{"post": "draft"}}
		if _, err := model.Query[Post]().Scope(Published).FromRouteBy(drafts, "post", "slug"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("a published query found the draft (%v), want not found", err)
		}
	})
}

func TestFindAndFromRouteKeepTheQuerysOrWhere(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		hello := find(t, conn, "hello")
		popular := find(t, conn, "popular")
		draft := find(t, conn, "draft")

		unpopular := model.Query[Post]().Where("votes", "<", 50).OrWhere("votes", ">", 400)

		if found, err := unpopular.Find(ctx, popular.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("Find by int64 returned %q (%v), want not found", found.Title, err)
		}
		if found, err := unpopular.Find(ctx, strconv.FormatInt(popular.ID, 10)); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("Find by string returned %q (%v), want not found", found.Title, err)
		}
		if found, err := unpopular.Find(ctx, hello.ID); err != nil || found.ID != hello.ID {
			t.Errorf("Find of matching row returned %q (%v), want Hello", found.Title, err)
		}

		posts, err := unpopular.OrderBy("title").FindMany(ctx, []int64{popular.ID})
		if err != nil || len(posts) != 0 {
			t.Errorf("FindMany of excluded key returned %v (%v), want none", posts, err)
		}
		posts, err = unpopular.FindMany(ctx, []int64{})
		if err != nil || len(posts) != 0 {
			t.Errorf("FindMany of no keys returned %v (%v), want none", posts, err)
		}
		posts, err = unpopular.OrderBy("title").FindMany(ctx, []int64{draft.ID, popular.ID, hello.ID})
		if err != nil || len(posts) != 2 || posts[0].Title != "Draft" || posts[1].Title != "Hello" {
			t.Errorf("FindMany returned %v (%v), want [Draft Hello]", posts, err)
		}

		byID := request{ctx, map[string]string{"post": strconv.FormatInt(popular.ID, 10)}}
		if found, err := unpopular.FromRoute(byID, "post"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRoute returned %q (%v), want not found", found.Title, err)
		}
		bySlug := request{ctx, map[string]string{"post": "popular"}}
		if found, err := unpopular.FromRouteBy(bySlug, "post", "slug"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteBy returned %q (%v), want not found", found.Title, err)
		}
		matchingSlug := request{ctx, map[string]string{"post": "draft"}}
		if found, err := unpopular.FromRouteBy(matchingSlug, "post", "slug"); err != nil || found.ID != draft.ID {
			t.Errorf("FromRouteBy of matching row returned %q (%v), want Draft", found.Title, err)
		}
	})
}

type PointerRoutePost struct {
	ID    int64
	Code  *Code
	Votes *int64
}

func (PointerRoutePost) TableName() string { return "modeltest_pointer_route_posts" }

func TestFromRouteByParsesPointerColumns(t *testing.T) {
	unavailable := db.Unavailable(errors.New("unreachable")).Context(t.Context())
	if _, err := model.FromRouteBy[PointerRoutePost](request{unavailable, map[string]string{"votes": "many"}}, "votes", "votes"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("FromRouteBy on *int64 with unparseable text returned %v, want NotFoundError", err)
	}
	if _, err := model.FromRouteBy[PointerRoutePost](request{unavailable, map[string]string{"code": "savings"}}, "code", "code"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("FromRouteBy on *Code with unparseable text returned %v, want NotFoundError", err)
	}

	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		schema := conn.Schema()
		if err := schema.DropIfExists(ctx, "modeltest_pointer_route_posts"); err != nil {
			t.Fatal(err)
		}
		if err := schema.Create(ctx, "modeltest_pointer_route_posts", func(table *db.Blueprint) {
			table.ID()
			table.String("code").Nullable()
			table.BigInteger("votes").Nullable()
		}); err != nil {
			t.Fatal(err)
		}
		code, votes := Code("SAVE"), int64(42)
		post := PointerRoutePost{Code: &code, Votes: &votes}
		if err := model.Create(ctx, &post); err != nil {
			t.Fatal(err)
		}

		byCode, err := model.FromRouteBy[PointerRoutePost](request{ctx, map[string]string{"code": "save"}}, "code", "code")
		if err != nil || byCode.ID != post.ID {
			t.Errorf("FromRouteBy on *Code returned %+v (%v), want post %d", byCode, err, post.ID)
		}
		byVotes, err := model.FromRouteBy[PointerRoutePost](request{ctx, map[string]string{"votes": "42"}}, "votes", "votes")
		if err != nil || byVotes.ID != post.ID {
			t.Errorf("FromRouteBy on *int64 returned %+v (%v), want post %d", byVotes, err, post.ID)
		}
		if _, err := model.FromRouteBy[PointerRoutePost](request{ctx, map[string]string{"votes": "many"}}, "votes", "votes"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteBy on *int64 with invalid text returned %v, want NotFoundError", err)
		}
	})
}

func TestARouteKeyNameThatIsNoColumnPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a RouteKeyName that names no column didn't panic")
		}
	}()
	model.Query[MisroutedPost]()
}

type MisroutedPost struct {
	ID    int64
	Title string
}

func (MisroutedPost) TableName() string    { return "modeltest_posts" }
func (MisroutedPost) RouteKeyName() string { return "permalink" }

func TestNestedRoutesFindTheParentsOwnChild(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		mine := request{ctx, map[string]string{"article": strconv.FormatInt(b.hello.ID, 10)}}
		article, err := model.Related[Article](&b.taylor, "articles").FromRoute(mine, "article")
		if err != nil || article.ID != b.hello.ID {
			t.Errorf("Taylor's article route found %+v (%v), want Hello", article, err)
		}
		theirs := request{ctx, map[string]string{"article": strconv.FormatInt(b.guest.ID, 10)}}
		if _, err := model.Related[Article](&b.taylor, "articles").FromRoute(theirs, "article"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("Taylor's article route found Abigail's article (%v), want not found", err)
		}
	})
}

func TestRouteKeyIsWhatALinkToTheModelHolds(t *testing.T) {
	post := SluggedPost{ID: 3, Slug: "hello"}
	for name, c := range map[string]struct {
		value  any
		column string
		want   any
	}{
		"a model's ID":                  {Post{ID: 3}, "", int64(3)},
		"a pointer to a model":          {&Post{ID: 3}, "", int64(3)},
		"the column RouteKeyName names": {post, "", "hello"},
		"the column the route names":    {post, "id", int64(3)},
		"a value that isn't a model":    {"draft", "", "draft"},
		"a struct without an ID":        {struct{ Name string }{"x"}, "", struct{ Name string }{"x"}},
	} {
		if got, err := model.RouteKey(c.value, c.column); err != nil || got != c.want {
			t.Errorf("%s: RouteKey returned %#v (%v), want %#v", name, got, err, c.want)
		}
	}
	if _, err := model.RouteKey(post, "permalink"); err == nil {
		t.Error("RouteKey of a column the model doesn't have returned no error")
	}
}

func TestRouteKeyOfAModelWithItsJoinRowIsItsModels(t *testing.T) {
	tagging := ArticleTag{Tag: Tag{ID: 7, Name: "go"}, Join: Tagging{Pinned: true}}
	for _, value := range []any{tagging, &tagging} {
		if key, err := model.RouteKey(value, ""); err != nil || key != int64(7) {
			t.Errorf("RouteKey of %T returned %#v (%v), want the tag's ID 7", value, key, err)
		}
	}
	if name, err := model.RouteKey(tagging, "name"); err != nil || name != "go" {
		t.Errorf("RouteKey of the tagging's name returned %#v (%v), want go", name, err)
	}
}
