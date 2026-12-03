package model_test

import (
	"context"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
)

func BenchmarkQueryToSQL(b *testing.B) {
	ctx := db.Unavailable(nil).Context(b.Context())
	for b.Loop() {
		q := model.Query[Article]().Where("votes", ">", 10).With("user", "comments").Latest("id")
		if _, _, err := q.ToSQL(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetWithRelations(b *testing.B) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(context.Background())
	for _, statement := range []string{
		"create table modeltest_users (id integer primary key autoincrement, name varchar(255) not null, email varchar(255) not null)",
		"create table modeltest_articles (id integer primary key autoincrement, user_id bigint not null, editor_id bigint null, author_email varchar(255) not null, title varchar(255) not null, votes integer not null)",
		"create table modeltest_comments (id integer primary key autoincrement, article_id bigint not null, user_id bigint not null, body varchar(255) not null, approved boolean not null)",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			b.Fatal(err)
		}
	}
	user := User{Name: "Taylor", Email: "taylor@example.com"}
	if err := model.Create(ctx, &user); err != nil {
		b.Fatal(err)
	}
	for range 10 {
		article := Article{UserID: user.ID, AuthorEmail: user.Email, Title: "Hello", Votes: 12}
		if err := model.Create(ctx, &article); err != nil {
			b.Fatal(err)
		}
		for range 3 {
			if err := model.Create(ctx, &Comment{ArticleID: article.ID, UserID: user.ID, Body: "Nice"}); err != nil {
				b.Fatal(err)
			}
		}
	}

	for b.Loop() {
		articles, err := model.Query[Article]().With("user", "comments").Get(ctx)
		if err != nil || len(articles) != 10 || len(articles[0].Comments) != 3 {
			b.Fatalf("read %d articles (%v)", len(articles), err)
		}
	}
}

// benchArticles returns a database with ten articles, each with three
// comments, and the user who wrote them.
func benchArticles(b *testing.B) (*db.DB, context.Context, User) {
	b.Helper()

	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(context.Background())
	for _, statement := range []string{
		"create table modeltest_users (id integer primary key autoincrement, name varchar(255) not null, email varchar(255) not null)",
		"create table modeltest_articles (id integer primary key autoincrement, user_id bigint not null, editor_id bigint null, author_email varchar(255) not null, title varchar(255) not null, votes integer not null)",
		"create table modeltest_comments (id integer primary key autoincrement, article_id bigint not null, user_id bigint not null, body varchar(255) not null, approved boolean not null)",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			b.Fatal(err)
		}
	}
	user := User{Name: "Taylor", Email: "taylor@example.com"}
	if err := model.Create(ctx, &user); err != nil {
		b.Fatal(err)
	}
	for range 10 {
		article := Article{UserID: user.ID, AuthorEmail: user.Email, Title: "Hello", Votes: 12}
		if err := model.Create(ctx, &article); err != nil {
			b.Fatal(err)
		}
		for range 3 {
			if err := model.Create(ctx, &Comment{ArticleID: article.ID, UserID: user.ID, Body: "Nice"}); err != nil {
				b.Fatal(err)
			}
		}
	}

	return conn, ctx, user
}

// BenchmarkGetWithCount loads an aggregate of each article's comments,
// whose row type and relation keys are built once.
func BenchmarkGetWithCount(b *testing.B) {
	_, ctx, _ := benchArticles(b)
	for b.Loop() {
		articles, err := model.Query[Article]().WithCount("comments").Get(ctx)
		if err != nil || len(articles) != 10 || articles[0].CommentsCount == nil || *articles[0].CommentsCount != 3 {
			b.Fatalf("read %d articles (%v)", len(articles), err)
		}
	}
}

// BenchmarkUpdateWithoutListeners updates a model with no listeners, which
// needs no copy of the row before the write.
func BenchmarkUpdateWithoutListeners(b *testing.B) {
	_, ctx, user := benchArticles(b)
	article := Article{UserID: user.ID, AuthorEmail: user.Email, Title: "Hello", Votes: 12}
	if err := model.Create(ctx, &article); err != nil {
		b.Fatal(err)
	}
	titles := [2]string{"Hello", "Goodbye"}
	i := 0
	for b.Loop() {
		i++
		if err := model.Update(ctx, &article, db.Values{"title": titles[i&1]}); err != nil {
			b.Fatal(err)
		}
	}
}
