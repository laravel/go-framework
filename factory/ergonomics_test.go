package factory_test

import (
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/factory"
	"go.laravel.com/model"
)

type hasOneProfile struct {
	ID     int64
	UserID int64
	Bio    string
}

func (hasOneProfile) TableName() string { return "factorytest_profiles" }

type hasOneUser struct {
	ID      int64
	Name    string
	Profile *hasOneProfile `model:"has_one,foreign_key=user_id"`
}

func (hasOneUser) TableName() string { return "factorytest_has_one_users" }

func TestFactoryHasOneAndAttachModels(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := conn.Context(t.Context())

	for _, stmt := range []string{
		`create table factorytest_has_one_users (id integer primary key autoincrement, name text not null)`,
		`create table factorytest_profiles (id integer primary key autoincrement, user_id integer not null, bio text not null)`,
		`create table factorytest_users (id integer primary key autoincrement, name text not null, email text not null, created_at text, updated_at text)`,
		`create table factorytest_posts (id integer primary key autoincrement, user_id integer not null, title text not null, created_at text, updated_at text)`,
		`create table factorytest_tags (id integer primary key autoincrement, name text not null)`,
		`create table factorytest_post_tag (post_id integer not null, tag_id integer not null)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	profileFactory := factory.New(func(f *factory.Faker) hasOneProfile {
		return hasOneProfile{Bio: "Laravel dev"}
	})
	userFactory := factory.New(func(f *factory.Faker) hasOneUser {
		return hasOneUser{Name: "Taylor"}
	})

	user, err := userFactory.HasOne("profile", profileFactory).Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if user.Profile == nil || user.Profile.Bio != "Laravel dev" || user.Profile.UserID != user.ID {
		t.Fatalf("HasOne did not create and load profile: %+v", user.Profile)
	}

	tagFactory := factory.New(func(f *factory.Faker) Tag { return Tag{Name: f.Word()} })
	tags, err := tagFactory.CreateMany(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}

	authorFactory := factory.New(func(f *factory.Faker) User {
		return User{Name: f.Name(), Email: f.Unique().Email()}
	})
	postFactory := factory.New(func(f *factory.Faker) Post {
		return Post{Title: f.Sentence()}
	}).For("user", authorFactory)

	post, err := postFactory.Attach("tags", tags...).Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(post.Tags) != 2 {
		t.Fatalf("Attach(tags...) attached %d tags, want 2", len(post.Tags))
	}
	if err := model.Load(ctx, &post, "tags"); err != nil || len(post.Tags) != 2 {
		t.Fatalf("reloaded tags = %d (%v), want 2", len(post.Tags), err)
	}
}
