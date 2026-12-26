package model_test

import (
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
	ctx := conn.Context(b.Context())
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

func BenchmarkGet1000TrackedModels(b *testing.B) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(b.Context())
	if _, err := conn.Exec(ctx, "create table modeltest_articles (id integer primary key autoincrement, user_id bigint not null, editor_id bigint null, author_email varchar(255) not null, title varchar(255) not null, votes integer not null)"); err != nil {
		b.Fatal(err)
	}
	batch := make([]Article, 1000)
	for i := range batch {
		batch[i] = Article{UserID: 1, AuthorEmail: "taylor@example.com", Title: "Hello World", Votes: int64(i)}
	}
	if err := model.InsertMany(ctx, batch); err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		articles, err := model.Query[Article]().Get(ctx)
		if err != nil || len(articles) != 1000 {
			b.Fatalf("read %d articles (%v)", len(articles), err)
		}
	}
}
