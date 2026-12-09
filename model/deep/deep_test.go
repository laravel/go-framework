package deep_test

import (
	"slices"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
	"go.laravel.com/model/deep"
)

type Country struct {
	ID       int64
	Name     string
	Users    []User    `model:"has_many"`
	Posts    []Post    `model:"custom"`
	Comments []Comment `model:"custom"`
	AComment *Comment  `model:"custom"`
	// PostsCount is filled by WithCount("posts").
	PostsCount *int `model:"count"`
}

func (Country) TableName() string { return "deeptest_countries" }

type User struct {
	ID        int64
	CountryID int64
	Name      string
	Posts     []Post `model:"has_many"`
}

func (User) TableName() string { return "deeptest_users" }

type Post struct {
	ID       int64
	UserID   int64
	Title    string
	Comments []Comment `model:"has_many"`
}

func (Post) TableName() string { return "deeptest_posts" }

type Comment struct {
	ID     int64
	PostID int64
	Body   string
}

func (Comment) TableName() string { return "deeptest_comments" }

var (
	countryUsers = model.Many(func(c *Country) *[]User { return &c.Users })
	userPosts    = model.Many(func(u *User) *[]Post { return &u.Posts })
	postComments = model.Many(func(p *Post) *[]Comment { return &p.Comments })

	// Two hops: countries → users → posts.
	countryPosts = deep.Many(func(c *Country) *[]Post { return &c.Posts }, countryUsers.Then(userPosts))
	// Three hops: countries → users → posts → comments.
	countryComments = deep.Many(func(c *Country) *[]Comment { return &c.Comments }, countryUsers.Then(userPosts).Then(postComments))
	countryAComment = deep.One(func(c *Country) **Comment { return &c.AComment }, countryUsers.Then(userPosts).Then(postComments))
)

func setup(t *testing.T) *db.DB {
	t.Helper()
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := conn.Context(t.Context())
	for _, statement := range []string{
		"create table deeptest_countries (id integer primary key autoincrement, name text not null)",
		"create table deeptest_users (id integer primary key autoincrement, country_id integer not null, name text not null)",
		"create table deeptest_posts (id integer primary key autoincrement, user_id integer not null, title text not null)",
		"create table deeptest_comments (id integer primary key autoincrement, post_id integer not null, body text not null)",
		"insert into deeptest_countries (name) values ('Japan'), ('France'), ('Empty')",
		// Japan has Aiko and Ren, France has Louis.
		"insert into deeptest_users (country_id, name) values (1, 'Aiko'), (1, 'Ren'), (2, 'Louis')",
		"insert into deeptest_posts (user_id, title) values (1, 'Sushi'), (1, 'Ramen'), (2, 'Onsen'), (3, 'Croissant')",
		"insert into deeptest_comments (post_id, body) values (1, 'Yum'), (3, 'Relaxing'), (3, 'Hot'), (4, 'Flaky')",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	return conn
}

func titles(posts []Post) []string {
	var out []string
	for _, p := range posts {
		out = append(out, p.Title)
	}
	slices.Sort(out)

	return out
}

func TestEagerLoadingReachesThroughEveryHop(t *testing.T) {
	conn := setup(t)
	ctx := conn.Context(t.Context())

	countries, err := model.Query[Country]().WithRel(countryPosts, countryComments, countryAComment).OrderBy("id").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(countries[0].Posts); !slices.Equal(got, []string{"Onsen", "Ramen", "Sushi"}) {
		t.Errorf("Japan's posts = %v, want Onsen, Ramen, Sushi", got)
	}
	if got := titles(countries[1].Posts); !slices.Equal(got, []string{"Croissant"}) {
		t.Errorf("France's posts = %v, want Croissant", got)
	}
	if len(countries[2].Posts) != 0 || len(countries[2].Comments) != 0 || countries[2].AComment != nil {
		t.Errorf("Empty has %+v, want nothing", countries[2])
	}
	if len(countries[0].Comments) != 3 || len(countries[1].Comments) != 1 {
		t.Errorf("comments per country = %d and %d, want 3 and 1", len(countries[0].Comments), len(countries[1].Comments))
	}
	if countries[0].AComment == nil {
		t.Errorf("Japan has no comment in AComment, want one")
	}
}

func TestRelatedHasAndCountWorkOnADeepRelationship(t *testing.T) {
	conn := setup(t)
	ctx := conn.Context(t.Context())
	japan, err := model.Find[Country](ctx, 1)
	if err != nil {
		t.Fatal(err)
	}

	posts, err := model.RelatedTo(&japan, countryPosts).Where("title", "!=", "Ramen").Get(ctx)
	if got := titles(posts); err != nil || !slices.Equal(got, []string{"Onsen", "Sushi"}) {
		t.Errorf("Japan's posts but Ramen = %v (%v), want Onsen, Sushi", got, err)
	}

	with, err := model.Query[Country]().HasRel(countryComments).OrderBy("id").Pluck[string](ctx, "name")
	if err != nil || !slices.Equal(with, []string{"Japan", "France"}) {
		t.Errorf("countries with comments = %v (%v), want Japan, France", with, err)
	}

	sushi, err := model.Query[Country]().
		WhereHasRel(countryPosts, func(q *model.Builder[Post]) *model.Builder[Post] { return q.Where("title", "=", "Sushi") }).
		Pluck[string](ctx, "name")
	if err != nil || !slices.Equal(sushi, []string{"Japan"}) {
		t.Errorf("countries with a Sushi post = %v (%v), want Japan", sushi, err)
	}

	counted, err := model.Query[Country]().WithCountRel(countryPosts).OrderBy("id").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var counts []int
	for _, c := range counted {
		counts = append(counts, *c.PostsCount)
	}
	if !slices.Equal(counts, []int{3, 1, 0}) {
		t.Errorf("post counts = %v, want 3, 1, 0", counts)
	}
}

func TestLazyLoadingAndLimitPerParent(t *testing.T) {
	conn := setup(t)
	ctx := conn.Context(t.Context())
	countries, err := model.Query[Country]().
		WithQuery(countryPosts.Name(), func(q *model.Builder[Post]) *model.Builder[Post] { return q.OrderBy("title").Limit(1) }).
		OrderBy("id").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(countries[0].Posts); !slices.Equal(got, []string{"Onsen"}) {
		t.Errorf("Japan's first post = %v, want Onsen alone", got)
	}
	if got := titles(countries[1].Posts); !slices.Equal(got, []string{"Croissant"}) {
		t.Errorf("France's first post = %v, want Croissant", got)
	}

	france := countries[1]
	france.Comments = nil
	if err := model.LoadRel(ctx, &france, countryComments); err != nil || len(france.Comments) != 1 || france.Comments[0].Body != "Flaky" {
		t.Errorf("France's comments = %+v (%v), want Flaky", france.Comments, err)
	}
}
