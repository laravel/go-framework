package model_test

import (
	"slices"
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

var (
	articleUser     = model.One(func(a *Article) **User { return &a.User })
	articleComments = model.Many(func(a *Article) *[]Comment { return &a.Comments })
	articleTags     = model.Many(func(a *Article) *[]Tag { return &a.Tags })
	commentUser     = model.One(func(c *Comment) **User { return &c.User })
)

func TestRelNamesTheRelationshipItsFieldHolds(t *testing.T) {
	for _, tt := range []struct {
		rel  model.Relation[Article]
		want string
	}{{articleUser, "user"}, {articleComments, "comments"}, {articleTags, "tags"}, {articleComments.Then(commentUser), "comments.user"}} {
		if got := tt.rel.Name(); got != tt.want {
			t.Errorf("Name() = %q, want %q", got, tt.want)
		}
	}
}

func TestRelQueriesLoadsAndEagerLoadsLikeItsName(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		b := related(t, conn)

		comments, err := model.RelatedTo(&b.hello, articleComments).WithRel(commentUser).Latest("id").Get(ctx)
		if err != nil || len(comments) != 3 || comments[0].User.Name != "Taylor" {
			t.Errorf("Hello's newest comment is %+v (%v), want Taylor's", comments, err)
		}

		articles, err := model.Query[Article]().WithRel(articleUser, articleTags).Where("id", "=", b.hello.ID).Get(ctx)
		if err != nil || len(articles) != 1 || articles[0].User == nil || len(articles[0].Tags) != 2 {
			t.Errorf("Hello with its user and tags is %+v (%v), want both loaded", articles, err)
		}

		nested, err := model.Query[Article]().WithRel(articleComments.Then(commentUser)).Where("id", "=", b.hello.ID).First(ctx)
		if err != nil || len(nested.Comments) != 3 || nested.Comments[0].User == nil {
			t.Errorf("Hello with its comments' users is %+v (%v), want each comment's user loaded", nested, err)
		}

		hello := b.hello
		hello.Comments = nil
		if err := model.LoadRel(ctx, &hello, articleComments); err != nil || len(hello.Comments) != 3 {
			t.Errorf("LoadRel loaded %d comments (%v), want 3", len(hello.Comments), err)
		}
	})
}

func TestRelFiltersAndCountsLikeItsName(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		b := related(t, conn)

		byName, err := model.Query[Article]().Has("comments").Pluck[int64](ctx, "id")
		if err != nil {
			t.Fatal(err)
		}
		byRel, err := model.Query[Article]().HasRel(articleComments).Pluck[int64](ctx, "id")
		if err != nil || !slices.Equal(byRel, byName) {
			t.Errorf("HasRel = %v (%v), want %v as Has gives", byRel, err, byName)
		}

		thanked, err := model.Query[Article]().
			WhereHasRel(articleComments, func(q *model.Builder[Comment]) *model.Builder[Comment] { return q.Where("body", "=", "Thanks") }).
			Pluck[int64](ctx, "id")
		if err != nil || !slices.Contains(thanked, b.hello.ID) {
			t.Errorf("articles with a Thanks comment = %v (%v), want Hello among them", thanked, err)
		}

		counted, err := model.Query[Article]().WithCountRel(articleComments).Where("id", "=", b.hello.ID).First(ctx)
		if err != nil || counted.CommentsCount == nil || *counted.CommentsCount != 3 {
			t.Errorf("Hello's comment count is %v (%v), want 3", counted.CommentsCount, err)
		}
	})
}

func TestRelPanicsForAFieldThatIsNotARelationship(t *testing.T) {
	editorID := model.One(func(a *Article) **int64 { return &a.EditorID })
	defer func() {
		if got := recover(); got == nil || !strings.Contains(got.(string), "isn't a relationship") {
			t.Errorf("recovered %v, want a panic saying the field isn't a relationship", got)
		}
	}()
	_ = editorID.Name()
}
