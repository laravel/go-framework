package model_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/urls"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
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

// scopedRequest is a request whose route scopes its parameters to a parent
// and binds some of them by a column.
type scopedRequest struct {
	request
	scopes map[string][2]string
	fields map[string]string
}

func (r scopedRequest) RouteScope(param string) (relation, parent string) {
	return r.scopes[param][0], r.scopes[param][1]
}

func (r scopedRequest) RouteField(param string) string { return r.fields[param] }

// wrapped is a request in a type that embeds another, as middleware may.
type wrapped struct{ scopedRequest }

// nested is the request of /users/{user}/articles/{article}, whose article is
// scoped to the user's "articles".
func nested(ctx context.Context, user, article string) scopedRequest {
	return scopedRequest{
		request: request{ctx, map[string]string{"user": user, "article": article}},
		scopes:  map[string][2]string{"article": {"articles", "user"}},
	}
}

func id(m int64) string { return strconv.FormatInt(m, 10) }

func TestAScopedRouteFindsOnlyTheParentsOwnChild(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		article, err := model.FromRouteIn[Article](nested(ctx, id(b.taylor.ID), id(b.hello.ID)), &b.taylor, "article")
		if err != nil || article.ID != b.hello.ID {
			t.Errorf("FromRouteIn found %+v (%v), want Hello", article, err)
		}
		_, err = model.FromRouteIn[Article](nested(ctx, id(b.taylor.ID), id(b.guest.ID)), &b.taylor, "article")
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn found Abigail's article through Taylor (%v), want not found", err)
		}
	})
}

func TestFromRouteInRefusesAParentThatTheRouteDoesNotName(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		// The URL names Abigail, but the handler passes Taylor: Hello is
		// Taylor's article, and still isn't found under Abigail's URL.
		_, err := model.FromRouteIn[Article](nested(ctx, id(b.abigail.ID), id(b.hello.ID)), &b.taylor, "article")
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn with another user than the URL's returned %v, want not found", err)
		}
		// A parent value that doesn't parse names no model either.
		_, err = model.FromRouteIn[Article](nested(ctx, "taylor", id(b.hello.ID)), &b.taylor, "article")
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn with an unparsable parent returned %v, want not found", err)
		}

		// A parent that the route binds by a column is compared by it.
		byEmail := nested(ctx, b.taylor.Email, id(b.hello.ID))
		byEmail.fields = map[string]string{"user": "email"}
		if article, err := model.FromRouteIn[Article](byEmail, &b.taylor, "article"); err != nil || article.ID != b.hello.ID {
			t.Errorf("FromRouteIn with the parent bound by email found %+v (%v), want Hello", article, err)
		}
		if _, err := model.FromRouteIn[Article](byEmail, &b.abigail, "article"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn with another user than the URL's email returned %v, want not found", err)
		}
	})
}

func TestFromRouteInFindsAChildByTheColumnTheRouteNames(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		bySlug := nested(ctx, id(b.taylor.ID), "Hello")
		bySlug.fields = map[string]string{"article": "title"}
		if article, err := model.FromRouteIn[Article](bySlug, &b.taylor, "article"); err != nil || article.ID != b.hello.ID {
			t.Errorf("FromRouteIn by title found %+v (%v), want Hello", article, err)
		}
		bySlug.request.params["article"] = "Guest"
		if _, err := model.FromRouteIn[Article](bySlug, &b.taylor, "article"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn by title found Abigail's article through Taylor (%v), want not found", err)
		}
	})
}

func TestFromRouteInFindsAManyToManyChildThroughItsParent(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		tag := func(article Article, tag Tag) scopedRequest {
			return scopedRequest{
				request: request{ctx, map[string]string{"article": id(article.ID), "tag": id(tag.ID)}},
				scopes:  map[string][2]string{"tag": {"tags", "article"}},
			}
		}
		if got, err := model.FromRouteIn[Tag](tag(b.hello, b.rust), &b.hello, "tag"); err != nil || got.ID != b.rust.ID {
			t.Errorf("FromRouteIn found %+v (%v), want Hello's rust tag", got, err)
		}
		if _, err := model.FromRouteIn[Tag](tag(b.hello, b.php), &b.hello, "tag"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn found a tag that Hello doesn't have (%v), want not found", err)
		}
		if _, err := model.FromRouteIn[Tag](tag(b.guest, b.rust), &b.guest, "tag"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FromRouteIn found Hello's rust tag through Guest (%v), want not found", err)
		}
	})
}

func TestAScopedParameterRefusesALookupWithoutItsParent(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())
		scoped := nested(ctx, id(b.taylor.ID), id(b.hello.ID))

		for name, find := range map[string]func(){
			"FromRoute":                      func() { _, _ = model.FromRoute[Article](scoped, "article") },
			"FromRouteBy":                    func() { _, _ = model.FromRouteBy[Article](scoped, "article", "id") },
			"Query.FromRoute":                func() { _, _ = model.Query[Article]().FromRoute(scoped, "article") },
			"Query.Where.FromRoute":          func() { _, _ = model.Query[Article]().Where("user_id", "=", b.taylor.ID).FromRoute(scoped, "article") },
			"Query.FromRouteBy":              func() { _, _ = model.Query[Article]().FromRouteBy(scoped, "article", "id") },
			"FromRoute on a wrapped request": func() { _, _ = model.FromRoute[Article](wrapped{scoped}, "article") },
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("%s of a scoped parameter didn't panic", name)
					}
				}()
				find()
			}()
		}

		// The relationship's own builder, with more clauses, stays open.
		for name, find := range map[string]func() (Article, error){
			"Related": func() (Article, error) {
				return model.Related[Article](&b.taylor, "articles").FromRoute(scoped, "article")
			},
			"Related.Where": func() (Article, error) {
				return model.Related[Article](&b.taylor, "articles").Where("votes", ">", 0).FromRoute(scoped, "article")
			},
		} {
			if article, err := find(); err != nil || article.ID != b.hello.ID {
				t.Errorf("%s(...).FromRoute of a scoped parameter found %+v (%v), want Hello", name, article, err)
			}
		}

		// Other parameters stay open.
		other := scopedRequest{request: scoped.request, scopes: map[string][2]string{"user": {"articles", "none"}}}
		if _, err := model.FromRoute[Article](other, "article"); err != nil {
			t.Errorf("FromRoute of an unscoped parameter returned %v", err)
		}
	})
}

func TestFromRouteInPanicsWhenTheRouteDoesNotScopeTheParameter(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())

		for name, r := range map[string]model.Request{
			"a route without scopes":           request{ctx, map[string]string{"article": "1"}},
			"a request that can't tell scopes": request{ctx, map[string]string{"user": id(b.taylor.ID), "article": "1"}},
			"another parameter's scope":        scopedRequest{request: request{ctx, nil}, scopes: map[string][2]string{"user": {"articles", "x"}}},
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("FromRouteIn on %s didn't panic", name)
					}
				}()
				_, _ = model.FromRouteIn[Article](r, &b.taylor, "article")
			}()
		}
	})
}

func TestFromRouteInPanicsForARelationshipThatDoesNotExist(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)
		ctx := conn.Context(t.Context())
		scoped := nested(ctx, id(b.taylor.ID), id(b.hello.ID))
		scoped.scopes = map[string][2]string{"article": {"posts", "user"}}

		defer func() {
			if recover() == nil {
				t.Error("FromRouteIn through a missing relationship didn't panic")
			}
		}()
		_, _ = model.FromRouteIn[Article](scoped, &b.taylor, "article")
	})
}

// requestScope is the application scope of a request in a test.
type requestScope struct {
	cfg    *config.Config
	logger *slog.Logger
	urls   *urls.Generator
}

func (s requestScope) Config() *config.Config { return s.cfg }
func (s requestScope) Logger() *slog.Logger   { return s.logger }
func (s requestScope) URLs() *urls.Generator  { return s.urls }

func TestARouterScopesNestedParametersEndToEnd(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		b := related(t, conn)

		var refused bool
		show := func(r *web.Request) *web.Response {
			user, err := model.FromRoute[User](r, "user")
			if err != nil {
				return web.Fail(err)
			}
			article, err := model.FromRouteIn[Article](r, &user, "article")
			if err != nil {
				return web.Fail(err)
			}

			return web.Text(article.Title)
		}
		unsafe := func(r *web.Request) (response *web.Response) {
			defer func() {
				if refused = recover() != nil; refused {
					response = web.Text("refused")
				}
			}()
			_, _ = model.FromRoute[Article](r, "article")

			return web.Text("loaded")
		}

		router := routing.New()
		router.Prefix("/users/{user}").ScopeBindings().Resource("articles", routing.Resource{Show: show})
		router.Get("/users/{user}/posts/{article}", show).ScopeBinding("article", "articles")
		router.Get("/users/{user}/unsafe/{article}", unsafe).ScopeBinding("article", "articles")
		router.Get("/articles/{article}", unsafe)
		handler, err := router.Handler()
		if err != nil {
			t.Fatal(err)
		}
		cfg, logger := config.Default(), slog.New(slog.DiscardHandler)
		client := webtest.New(t, &web.Kernel{
			Config:  cfg,
			Handler: handler,
			Logger:  logger,
			Scope: func(r *web.Request) context.Context {
				return conn.Context(scope.With(r.Context(), requestScope{cfg: cfg, logger: logger, urls: &urls.Generator{Root: cfg.App.URL}}))
			},
		})

		user, hello, guest := id(b.taylor.ID), id(b.hello.ID), id(b.guest.ID)
		client.Get("/users/" + user + "/articles/" + hello).AssertOK().AssertSee("Hello")
		client.Get("/users/" + user + "/posts/" + hello).AssertOK().AssertSee("Hello")
		client.Get("/users/" + user + "/articles/" + guest).AssertNotFound()
		client.Get("/users/" + id(b.abigail.ID) + "/articles/" + hello).AssertNotFound()

		client.Get("/users/" + user + "/unsafe/" + hello).AssertSee("refused")
		if !refused {
			t.Error("FromRoute on a scoped parameter of a real route didn't panic")
		}
		refused = false
		client.Get("/articles/" + guest).AssertSee("loaded")
		if refused {
			t.Error("FromRoute on a route without a scope panicked")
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
