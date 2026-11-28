package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/search"
	"go.laravel.com/searchtest"
	"go.laravel.com/web"
)

type author struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (author) TableName() string { return "searchtest_authors" }

type post struct {
	ID        int64     `json:"id" search:"text"`
	UserID    int64     `json:"user_id" search:"filter"`
	Title     string    `json:"title" search:"text,weight=3"`
	Slug      string    `json:"slug" search:"prefix,filter"`
	Body      string    `json:"body" search:"fulltext"`
	Published bool      `json:"published" search:"filter"`
	Views     int64     `json:"views"`
	CreatedAt time.Time `json:"created_at" search:"filter,sort"`
	UpdatedAt time.Time `json:"updated_at"`
	User      *author   `json:"user,omitzero" model:"belongs_to,foreign_key=user_id"`
}

func (post) TableName() string { return "searchtest_posts" }

// published is a post whose index holds only the published rows.
type published struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title" search:"text"`
	Published bool      `json:"published"`
	Views     int64     `json:"views"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (published) TableName() string   { return "searchtest_posts" }
func (published) SearchIndex() string { return "published_posts" }

func (published) SearchIndexed(q *model.Builder[published]) *model.Builder[published] {
	return q.WhereEq("published", true)
}

// counted is a published post that reindexes only when its title changes.
type counted published

func (counted) TableName() string   { return "searchtest_posts" }
func (counted) SearchIndex() string { return "counted_posts" }

func (counted) SearchIndexed(q *model.Builder[counted]) *model.Builder[counted] {
	return q.WhereEq("published", true)
}

func (counted) SearchNeedsReindex(e model.Updated[counted]) bool {
	_, ok := e.Changed("title")
	return ok
}

var drivers = []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver}

// databases are the databases that tests run on: SQLite, and PostgreSQL,
// MySQL, and MariaDB when LARAVEL_TEST_POSTGRES_URL, LARAVEL_TEST_MYSQL_URL,
// and LARAVEL_TEST_MARIADB_URL are set.
func databases(t *testing.T) []struct{ name, url string } {
	return []struct{ name, url string }{
		{"sqlite", "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")},
		{"postgres", os.Getenv("LARAVEL_TEST_POSTGRES_URL")},
		{"mysql", os.Getenv("LARAVEL_TEST_MYSQL_URL")},
		{"mariadb", os.Getenv("LARAVEL_TEST_MARIADB_URL")},
	}
}

// eachDatabase runs test on each of [databases], with empty author and post
// tables and a configuration for an application on them.
func eachDatabase(t *testing.T, test func(t *testing.T, cfg *config.Config, conn *db.DB)) {
	t.Helper()
	for _, u := range databases(t) {
		t.Run(u.name, func(t *testing.T) {
			if u.url == "" {
				t.Skip("no database URL is set")
			}
			conn, err := db.Open(db.Config{URL: u.url}, drivers...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			createTables(t, conn)

			cfg := laraveltest.Config()
			cfg.Database.URL = u.url
			test(t, cfg, conn)
		})
	}
}

func createTables(t *testing.T, conn *db.DB) {
	t.Helper()
	ctx, schema := t.Context(), conn.Schema()
	for _, table := range []string{"searchtest_posts", "searchtest_authors", "searchtest_jobs", "searchtest_failed_jobs", "searchtest_cache", "searchtest_cache_locks"} {
		if err := schema.DropIfExists(ctx, table); err != nil {
			t.Fatal(err)
		}
	}
	tables := map[string]func(table *db.Blueprint){
		"searchtest_authors": func(table *db.Blueprint) {
			table.ID()
			table.String("name")
		},
		"searchtest_posts": func(table *db.Blueprint) {
			table.ID()
			table.BigInteger("user_id")
			table.String("title")
			table.String("slug")
			table.Text("body")
			table.Boolean("published")
			table.BigInteger("views").Default(0)
			table.Timestamps()
			if conn.Dialect() != db.SQLite {
				table.FullText("body")
			}
		},
		"searchtest_jobs": func(table *db.Blueprint) {
			table.ID()
			table.String("queue").Index()
			table.LongText("payload")
			table.Integer("attempts").Default(0)
			table.Timestamp("reserved_at").Nullable()
			table.Timestamp("available_at")
			table.Timestamp("created_at")
		},
		"searchtest_cache": func(table *db.Blueprint) {
			table.String("key").Primary()
			table.MediumText("value")
			table.Timestamp("expiration").Index()
		},
		"searchtest_cache_locks": func(table *db.Blueprint) {
			table.String("key").Primary()
			table.String("owner")
			table.Timestamp("expiration").Index()
		},
		"searchtest_failed_jobs": func(table *db.Blueprint) {
			table.ID()
			table.String("uuid").Unique()
			table.Text("connection")
			table.Text("queue")
			table.LongText("payload")
			table.LongText("exception")
			table.Timestamp("failed_at")
		},
	}
	for _, name := range []string{"searchtest_authors", "searchtest_posts", "searchtest_jobs", "searchtest_failed_jobs", "searchtest_cache", "searchtest_cache_locks"} {
		if err := schema.Create(ctx, name, tables[name]); err != nil {
			t.Fatal(err)
		}
	}
}

func newClient(t *testing.T, cfg *config.Config) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{
		Config:     cfg,
		Drivers:    drivers,
		Searchable: []any{post{}, published{}, counted{}},
	})
}

// seed creates Taylor, Abigail, and their posts.
func seed(t *testing.T, ctx context.Context) (taylor, abigail author, posts []post) {
	t.Helper()
	taylor, abigail = author{Name: "Taylor"}, author{Name: "Abigail"}
	for _, a := range []*author{&taylor, &abigail} {
		if err := model.Create(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i, p := range []post{
		{UserID: taylor.ID, Title: "Hello World", Slug: "hello-world", Body: "A first post.", Published: true},
		{UserID: taylor.ID, Title: "Carbonara at home", Slug: "carbonara", Body: "Guanciale, eggs, and pecorino.", Published: true},
		{UserID: abigail.ID, Title: "Weeknight dinners", Slug: "weeknight-dinners", Body: "Carbonara takes fifteen minutes.", Published: true},
		{UserID: abigail.ID, Title: "Draft about carbonara", Slug: "draft", Body: "Unfinished.", Published: false},
	} {
		p.CreatedAt = at.AddDate(0, 0, i)
		if err := model.Create(ctx, &p); err != nil {
			t.Fatal(err)
		}
		posts = append(posts, p)
	}

	return taylor, abigail, posts
}

// titles returns a function that returns the sorted titles of the models a
// search returned, and fails t on the search's error.
func titles[T any](t *testing.T) func(models []T, err error) []string {
	t.Helper()
	return func(models []T, err error) []string {
		t.Helper()
		return sortedTitles(t, models, err)
	}
}

func sortedTitles[T any](t *testing.T, models []T, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range models {
		switch m := any(m).(type) {
		case post:
			out = append(out, m.Title)
		case published:
			out = append(out, m.Title)
		}
	}
	slices.Sort(out)

	return out
}

func TestTheDatabaseEngineMatchesEachTaggedTextField(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		_, _, posts := seed(t, ctx)

		for _, test := range []struct {
			terms string
			want  []string
		}{
			// The title contains the terms, without regard to case.
			{"hello", []string{"Hello World"}},
			// The slug starts with the terms, and "dinners" is only in its middle.
			{"weeknight", []string{"Weeknight dinners"}},
			{"dinners", []string{"Weeknight dinners"}},
			// "carbonara" is in two titles and, as a word, in a body.
			{"carbonara", []string{"Carbonara at home", "Draft about carbonara", "Weeknight dinners"}},
			// "eggs" is a word of the body only.
			{"eggs", []string{"Carbonara at home"}},
			// The key matches when the terms are the key.
			{fmt.Sprint(posts[0].ID), []string{"Hello World"}},
		} {
			got := titles[post](t)(search.Query[post](test.terms).Get(ctx))
			if !slices.Equal(got, test.want) {
				t.Errorf("searching %q found %q, want %q", test.terms, got, test.want)
			}
		}

		// "world" is in the middle of a slug, which matches from its start.
		if got := titles[post](t)(search.Query[post]("-world").Get(ctx)); got != nil {
			t.Errorf("searching the middle of a prefix field found %q, want nothing", got)
		}
	})
}

func TestMultiWordSearchesMatchEveryWordInAnyOrder(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		taylor, _, _ := seed(t, ctx)
		for _, p := range []post{
			{Title: "Tomato basil soup", Slug: "tomato-basil-soup", Body: "Simmer the tomatoes."},
			{Title: "Penne arrabbiata", Slug: "penne-arrabbiata", Body: "Penne in a spicy tomato sauce."},
			{Title: "Pho", Slug: "pho", Body: "Noodle soup with the herbs."},
		} {
			p.UserID = taylor.ID
			if err := model.Create(ctx, &p); err != nil {
				t.Fatal(err)
			}
		}

		for _, test := range []struct {
			terms string
			want  []string
		}{
			// The soup's title has both words, and the sauce has only tomato.
			{"tomato soup", []string{"Tomato basil soup"}},
			{"soup tomato", []string{"Tomato basil soup"}},
			// One word is in the title, and the other in the body.
			{"carbonara eggs", []string{"Carbonara at home"}},
			// Full-text search leaves out "the", which doesn't drop every row
			// that says soup...
			{"the soup", []string{"Pho", "Tomato basil soup"}},
		} {
			got := titles[post](t)(search.Query[post](test.terms).Get(ctx))
			slices.Sort(got)
			if !slices.Equal(got, test.want) {
				t.Errorf("searching %q found %q, want %q", test.terms, got, test.want)
			}
		}
	})
}

func TestSearchesFilterSortAndLimit(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		taylor, abigail, posts := seed(t, ctx)
		carbonara := search.Query[post]("carbonara")
		onlyAbigails := func(b *search.Builder[post]) *search.Builder[post] { return b.WhereEq("user_id", abigail.ID) }

		for name, test := range map[string]struct {
			query *search.Builder[post]
			want  []string
		}{
			"WhereEq":    {carbonara.WhereEq("published", true), []string{"Carbonara at home", "Weeknight dinners"}},
			"WhereNe":    {carbonara.WhereNe("user_id", abigail.ID), []string{"Carbonara at home"}},
			"WhereIn":    {carbonara.WhereIn("user_id", []int64{taylor.ID, abigail.ID}), []string{"Carbonara at home", "Draft about carbonara", "Weeknight dinners"}},
			"WhereNotIn": {carbonara.WhereNotIn("id", []int64{posts[1].ID}), []string{"Draft about carbonara", "Weeknight dinners"}},
			"WhereGe":    {carbonara.WhereGe("created_at", posts[2].CreatedAt), []string{"Draft about carbonara", "Weeknight dinners"}},
			"WhereLt":    {carbonara.WhereLt("created_at", posts[2].CreatedAt), []string{"Carbonara at home"}},
			"When false": {carbonara.When(false, onlyAbigails), []string{"Carbonara at home", "Draft about carbonara", "Weeknight dinners"}},
			"When true":  {carbonara.When(true, onlyAbigails), []string{"Draft about carbonara", "Weeknight dinners"}},
		} {
			if got := titles[post](t)(test.query.Get(ctx)); !slices.Equal(got, test.want) {
				t.Errorf("%s found %q, want %q", name, got, test.want)
			}
		}

		oldest, err := carbonara.Oldest("created_at").Limit(2).Get(ctx)
		if err != nil || len(oldest) != 2 || oldest[0].Title != "Carbonara at home" || oldest[1].Title != "Weeknight dinners" {
			t.Errorf("the two oldest are %+v (%v), want Carbonara at home, then Weeknight dinners", oldest, err)
		}
		latest, err := carbonara.Latest("created_at").First(ctx)
		if err != nil || latest.Title != "Draft about carbonara" {
			t.Errorf("the latest is %q (%v), want Draft about carbonara", latest.Title, err)
		}
		keys, err := carbonara.OrderByDesc("id").Keys(ctx)
		if want := []any{posts[3].ID, posts[2].ID, posts[1].ID}; err != nil || !slices.Equal(keys, want) {
			t.Errorf("Keys returned %v (%v), want %v", keys, err, want)
		}
		withUser, err := carbonara.WhereEq("user_id", taylor.ID).With("user").First(ctx)
		if err != nil || withUser.User == nil || withUser.User.Name != "Taylor" {
			t.Errorf("With loaded %+v (%v), want the post's author", withUser.User, err)
		}
	})
}

func TestTheDatabaseEngineRanksFullTextMatches(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		if conn.Dialect() == db.SQLite {
			t.Skip("SQLite has no full-text search to rank by")
		}
		ctx := newClient(t, cfg).Context()
		_, _, posts := seed(t, ctx)
		long := post{UserID: posts[0].UserID, Title: "Pasta", Slug: "pasta", Body: "Carbonara, carbonara, and more carbonara."}
		if err := model.Create(ctx, &long); err != nil {
			t.Fatal(err)
		}

		// The body that says carbonara three times ranks first, though its key
		// is the newest. Titles that only contain it rank last, newest first.
		keys, err := search.Query[post]("carbonara").Keys(ctx)
		if want := []any{long.ID, posts[2].ID, posts[3].ID, posts[1].ID}; err != nil || !slices.Equal(keys, want) {
			t.Errorf("the keys are %v (%v), want %v", keys, err, want)
		}
	})
}

// postFields holds a post's columns, which shared embeds with its ID.
type postFields struct {
	ID    int64  `json:"id"`
	Title string `json:"title" search:"text"`
	Slug  string `json:"slug" search:"filter"`
}

type shared struct {
	postFields
	UserID    int64     `json:"user_id"`
	Body      string    `json:"body"`
	Published bool      `json:"published"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (shared) TableName() string   { return "searchtest_posts" }
func (shared) SearchIndex() string { return "shared_posts" }

func TestAModelsKeyMayComeFromAnEmbeddedStruct(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{shared{}}})
		ctx := client.Context()
		first := shared{postFields: postFields{Title: "Carbonara at home", Slug: "carbonara"}}
		second := shared{postFields: postFields{Title: "Carbonara for two", Slug: "for-two"}}
		for _, p := range []*shared{&first, &second} {
			if err := model.Create(ctx, p); err != nil {
				t.Fatal(err)
			}
		}

		keys, err := search.Query[shared]("carbonara").Keys(ctx)
		if want := []any{second.ID, first.ID}; err != nil || !slices.Equal(keys, want) {
			t.Errorf("the database engine found %v, %v, want %v, newest first", keys, err, want)
		}
		index := searchtest.New(client)
		if err := search.Sync(ctx, []shared{first, second}); err != nil {
			t.Fatal(err)
		}
		index.AssertIndexed(first)
		found, err := search.Query[shared]("carbonara").WhereEq("slug", "for-two").Get(ctx)
		if err != nil || len(found) != 1 || found[0].ID != second.ID {
			t.Errorf("the fake found %+v, %v, want the second post", found, err)
		}
	})
}

func TestAnEmptySearchAnswers422(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Config:     laraveltest.Config(),
		Drivers:    drivers,
		Searchable: []any{post{}},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/search", func(r *web.Request) *web.Response {
				posts, err := search.Query[post](r.Query("q")).Get(r)
				if err != nil {
					return web.Fail(err)
				}
				return web.JSON(posts)
			})
		}},
	})

	client.WithHeader("Accept", "application/json").Get("/search?q=+").AssertStatus(422).AssertJSON(map[string]any{"message": "Enter something to search for."})
	client.AssertNothingReported()
}

func TestSearchesNeedTermsAndTaggedFiltersAndSorts(t *testing.T) {
	ctx := newClient(t, laraveltest.Config()).Context()

	for _, terms := range []string{"", "   "} {
		_, err := search.Query[post](terms).Get(ctx)
		want := "search: `search.Query[search_test.post]` needs search terms, and they're empty; handle an empty query before calling `search.Query`, such as by listing the rows with `model.Query[search_test.post]()`"
		if !errors.Is(err, search.ErrEmptyQuery) || err.Error() != want {
			t.Errorf("searching %q returned %v, want %q, matching ErrEmptyQuery", terms, err, want)
		}
	}
	for name, test := range map[string]struct {
		query *search.Builder[post]
		want  string
	}{
		"filter": {search.Query[post]("hi").WhereEq("views", 3), "search: a search of `search_test.post` can't filter on `views`, which isn't tagged `search:\"filter\"`; add `filter` to the search tag of `search_test.post`'s `Views` field"},
		"sort":   {search.Query[post]("hi").OrderBy("title"), "search: a search of `search_test.post` can't sort on `title`, which isn't tagged `search:\"sort\"`; add `sort` to the search tag of `search_test.post`'s `Title` field"},
		"column": {search.Query[post]("hi").WhereEq("titel", 3), "search: `search_test.post` has no column `titel`"},
	} {
		if _, err := test.query.Get(ctx); err == nil || err.Error() != test.want {
			t.Errorf("%s returned %v, want %q", name, err, test.want)
		}
	}
	type unlisted struct{ ID int64 }
	if _, err := search.Query[unlisted]("hi").Get(ctx); err == nil || !strings.Contains(err.Error(), "list search_test.unlisted{} in laravel.Options.Searchable") {
		t.Errorf("searching an unlisted model returned %v", err)
	}
}

func TestOptionsNeverPageAndLimitIsPositive(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Search.Engine = "discard"
	ctx := newClient(t, cfg).Context()

	for _, name := range []string{"page", "hitsPerPage", "per_page", "offset", "limit", "top_k"} {
		for mode, s := range map[string]*search.Builder[post]{"text": search.Query[post]("hi"), "semantic": search.Query[post]("hi").Semantic(), "hybrid": search.Query[post]("hi").Hybrid()} {
			want := "search: Options sets `" + name + "`, but Laravel pages every search itself; size the page with Limit or Paginate instead"
			if _, err := s.Options(map[string]any{name: 2}).Get(ctx); err == nil || err.Error() != want {
				t.Errorf("the %s search with %s returned %v, want %q", mode, name, err, want)
			}
		}
	}
	for _, n := range []int{0, -1} {
		want := fmt.Sprintf("search: Limit takes a positive number of models, but the search of `search_test.post` passed %d; pass at least 1, or remove Limit", n)
		if _, err := search.Query[post]("hi").Limit(n).Get(ctx); err == nil || err.Error() != want {
			t.Errorf("Limit(%d) returned %v, want %q", n, err, want)
		}
	}
}

func TestEnginesWithoutIndexesHaveNoIndexToChange(t *testing.T) {
	for _, engine := range []string{"database", "discard"} {
		cfg := laraveltest.Config()
		cfg.Search.Engine = engine
		client := newClient(t, cfg)
		client.Command("search:index").AssertSuccessful().AssertErrorOutputContains("The `" + engine + "` engine keeps no indexes, so there's no index to create.")
		client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("The `" + engine + "` engine keeps no indexes, so there's no index to create.")
		client.Command("search:flush post").AssertSuccessful().AssertErrorOutputContains("The `" + engine + "` engine keeps no indexes, so there's no index `searchtest_posts` to flush.")
		client.Command("search:delete-index post").AssertSuccessful().AssertErrorOutputContains("The `" + engine + "` engine keeps no indexes, so there's no index `searchtest_posts` to delete.")
		// An old index's name succeeds, so a deploy script that deletes it
		// runs on every engine, while the commands that take a model still
		// name an unknown one...
		client.Command("search:delete-index old_posts").AssertSuccessful().AssertErrorOutputContains("The `" + engine + "` engine keeps no indexes, so there's no index `old_posts` to delete.")
		client.Command("search:index Nope").AssertFailed().AssertErrorOutputContains("search: no searchable model is called `Nope`; the searchable models are search_test.post")
		client.Command("search:flush Nope").AssertFailed().AssertErrorOutputContains("search: no searchable model is called `Nope`; the searchable models are search_test.post")
	}
}

func TestPercentAndUnderscoreInTheTermsMatchOnlyThemselves(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := newClient(t, cfg)
		ctx := client.Context()
		for _, p := range []post{
			{Title: "snake_case names", Slug: "snake_case"},
			{Title: "snakeXcase names", Slug: "snakeXcase"},
			{Title: "100% juice", Slug: "100%-juice"},
			{Title: "1000 juices", Slug: "1000-juices"},
			{Title: `C:\temp files`, Slug: `c:\temp`},
			{Title: "C:temp files", Slug: "c:temp"},
		} {
			if err := model.Create(ctx, &p); err != nil {
				t.Fatal(err)
			}
		}

		for _, test := range []struct {
			terms string
			want  []string
		}{
			// The title holds the terms, and the slug starts with them.
			{"snake_case", []string{"snake_case names"}},
			{"100%", []string{"100% juice"}},
			{`c:\temp`, []string{`C:\temp files`}},
		} {
			if got := titles[post](t)(search.Query[post](test.terms).Get(ctx)); !slices.Equal(got, test.want) {
				t.Errorf("searching %q found %q, want %q", test.terms, got, test.want)
			}
		}

		// The fake matches the terms the same way.
		searchtest.New(client)
		if err := search.Sync(ctx, model.Query[post]()); err != nil {
			t.Fatal(err)
		}
		if got := titles[post](t)(search.Query[post]("snake_case").Get(ctx)); !slices.Equal(got, []string{"snake_case names"}) {
			t.Errorf("the fake found %q for snake_case, want only snake_case names", got)
		}
	})
}

func TestTiesStayInKeyOrderAfterExplicitOrders(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		var keys []any
		for _, title := range []string{"Tied one", "Tied two", "Tied three"} {
			p := post{Title: title, Slug: "tied", CreatedAt: at}
			if err := model.Create(ctx, &p); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, p.ID)
		}

		got, err := search.Query[post]("tied").Oldest("created_at").Keys(ctx)
		if want := []any{keys[2], keys[1], keys[0]}; err != nil || !slices.Equal(got, want) {
			t.Errorf("the tied posts' keys are %v (%v), want the newest key first, %v", got, err, want)
		}
	})
}

func TestQueuedSyncsOfAppsWithOtherPrefixesDontReplaceEachOther(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		// Both applications keep their jobs and their cache in the same tables...
		cfg.Search.Queue = true
		cfg.Queue.Default = "database"
		jobs := cfg.Queue.Connections["database"]
		jobs.Table = "searchtest_jobs"
		cfg.Queue.Connections["database"] = jobs
		cfg.Queue.Failed.Table = "searchtest_failed_jobs"
		cfg.Cache.Store = "database"
		cfg.Cache.Table, cfg.Cache.LockTable = "searchtest_cache", "searchtest_cache_locks"
		other := *cfg
		cfg.Search.Prefix, other.Search.Prefix = "blog_", "docs_"

		var clients []*laraveltest.Client
		for _, c := range []*config.Config{cfg, &other} {
			client := newClient(t, c)
			searchtest.New(client)
			clients = append(clients, client)
		}
		p := post{Title: "Shared", Slug: "shared"}
		if err := model.Create(clients[0].Context(), &p); err != nil {
			t.Fatal(err)
		}
		if err := model.Update(clients[1].Context(), &p, db.Values{"title": "Shared by both"}); err != nil {
			t.Fatal(err)
		}
		clients[0].AssertDatabaseCount("searchtest_jobs", 2)

		if _, err := db.Table("searchtest_jobs").On(conn).Update(t.Context(), db.Values{"available_at": time.Now()}); err != nil {
			t.Fatal(err)
		}
		clients[0].Command("queue:work --stop-when-empty").AssertSuccessful().AssertErrorOutputMissing("debounced")
	})
}

func TestPaginatorsKeepTheRequestsQueryString(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		seed(t, ctx)
		link, _ := url.Parse("/posts?q=carbonara&sort=new")
		page := pagination.Page{Number: 1, Size: 2, URL: link}

		posts, err := search.Query[post]("carbonara").Paginate(ctx, page)
		if err != nil {
			t.Fatal(err)
		}
		if posts.Total() != 3 || len(posts.Items()) != 2 || posts.NextPageURL() != "/posts?q=carbonara&sort=new&page=2" {
			t.Errorf("the page has %d of %d posts and links %q, want 2 of 3 and /posts?q=carbonara&sort=new&page=2", len(posts.Items()), posts.Total(), posts.NextPageURL())
		}
		simple, err := search.Query[post]("carbonara").SimplePaginate(ctx, page)
		if err != nil {
			t.Fatal(err)
		}
		if len(simple.Items()) != 2 || simple.NextPageURL() != "/posts?q=carbonara&sort=new&page=2" {
			t.Errorf("the simple page has %d posts and links %q", len(simple.Items()), simple.NextPageURL())
		}
	})
}

func TestTheDatabaseEngineSearchesOnlyTheRowsSearchIndexedKeeps(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		ctx := newClient(t, cfg).Context()
		seed(t, ctx)

		got := titles[published](t)(search.Query[published]("carbonara").Get(ctx))
		if want := []string{"Carbonara at home"}; !slices.Equal(got, want) {
			t.Errorf("found %q, want only the published title match %q", got, want)
		}
	})
}

func TestNewNamesTheFieldsOfBadTags(t *testing.T) {
	type untagged struct {
		ID    int64
		Title string
	}
	type misspelled struct {
		ID    int64
		Title string `search:"text"`
		Done  bool   `search:"filtr"`
	}
	type textNumber struct {
		ID    int64
		Votes int64 `search:"text"`
	}
	type undimensioned struct {
		ID        int64
		Title     string    `search:"text"`
		Embedding db.Vector `search:"embedding"`
	}
	type filteredEmbedding struct {
		ID        int64
		Title     string    `search:"text"`
		Embedding db.Vector `search:"embedding,dimensions=3,filter"`
	}
	type floats struct {
		ID        int64
		Title     string    `search:"text"`
		Embedding []float32 `search:"embedding,dimensions=3"`
	}
	for _, test := range []struct {
		model any
		want  string
	}{
		{untagged{}, `search: search_test.untagged has no field that a search matches: tag the fields to search with search:"text", search:"prefix", or search:"fulltext", such as a Title string field`},
		{misspelled{}, `search: search_test.misspelled.Done has the search tag option "filtr", which isn't one of text, prefix, fulltext, weight=N with N at least 1, filter, sort, and embedding with dimensions=N`},
		{textNumber{}, "search: search_test.textNumber.Votes is tagged to match text, but it's a int64: tag a string field"},
		{undimensioned{}, `search: search_test.undimensioned.Embedding is tagged embedding without the vector's dimensions: add the vector column's dimensions, such as search:"embedding,dimensions=1536"`},
		{filteredEmbedding{}, `search: search_test.filteredEmbedding.Embedding is tagged embedding, so it holds only the vector, and a search doesn't match, weigh, filter, or sort by it: tag it search:"embedding,dimensions=N" alone`},
		{floats{}, "search: search_test.floats.Embedding is tagged embedding, but it's a []float32: tag a db.Vector field"},
	} {
		_, err := laravel.New(laravel.Options{Config: laraveltest.Config(), Searchable: []any{test.model}})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("New returned %v, want an error containing %q", err, test.want)
		}
	}
}

func TestModelWritesSyncTheIndex(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := newClient(t, cfg)
		index := searchtest.New(client)
		ctx := client.Context()
		_, _, posts := seed(t, ctx)

		index.AssertIndexed(posts[0])
		draft := posts[3]
		if got := index.Documents[post]()[0]; got["title"] != "Draft about carbonara" || got["views"] != nil || got["created_at"] != draft.CreatedAt.Unix() {
			t.Errorf("the newest document is %v, want only the key and tagged fields, with times in Unix seconds", got)
		}

		// The published index holds only the published posts. Writes
		// through published sync it, as writes through post sync post's.
		asPublished := published{ID: draft.ID, Title: draft.Title, Published: false}
		if err := model.Update(ctx, &asPublished, db.Values{"published": true}); err != nil {
			t.Fatal(err)
		}
		index.AssertIndexed(asPublished)
		index.AssertNotIndexed(published{ID: posts[0].ID})
		if err := model.Update(ctx, &asPublished, db.Values{"published": false}); err != nil {
			t.Fatal(err)
		}
		index.AssertNotIndexed(asPublished)

		// The fake answers searches from the documents it holds.
		found := titles[post](t)(search.Query[post]("CARBONARA").WhereEq("published", true).Get(ctx))
		if want := []string{"Carbonara at home", "Weeknight dinners"}; !slices.Equal(found, want) {
			t.Errorf("the fake found %q, want the published posts that mention carbonara, %q", found, want)
		}

		if err := model.Delete(ctx, &posts[0]); err != nil {
			t.Fatal(err)
		}
		index.AssertNotIndexed(posts[0])
	})
}

func TestUpdatesSyncOnlyWhenTheyChangeWhatTheIndexHolds(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := newClient(t, cfg)
		index := searchtest.New(client)
		ctx := client.Context()
		_, _, posts := seed(t, ctx)
		hello := posts[0]
		asCounted := counted{ID: hello.ID, Title: hello.Title, Published: true}
		for _, q := range []any{model.Query[published](), model.Query[counted]()} {
			if err := search.Sync(ctx, q); err != nil {
				t.Fatal(err)
			}
		}

		// Change the rows behind the index's back, so a sync shows in it.
		if _, err := db.Table("searchtest_posts").Where("id", "=", hello.ID).Update(ctx, db.Values{"title": "Changed in place"}); err != nil {
			t.Fatal(err)
		}
		title := func(id int64, documents []map[string]any) any {
			for _, d := range documents {
				if d["id"] == id {
					return d["title"]
				}
			}
			return nil
		}

		// views isn't tagged, so post skips the sync. published has
		// SearchIndexed, whose columns Laravel can't read, so it syncs.
		if err := model.Increment(ctx, &hello, "views", 1); err != nil {
			t.Fatal(err)
		}
		if got := title(hello.ID, index.Documents[post]()); got != "Hello World" {
			t.Errorf("after a views update, the post's document has the title %v, want Hello World", got)
		}
		asPublished := published{ID: hello.ID, Published: true}
		if err := model.Increment(ctx, &asPublished, "views", 1); err != nil {
			t.Fatal(err)
		}
		if got := title(hello.ID, index.Documents[published]()); got != "Changed in place" {
			t.Errorf("after a views update, the published document has the title %v, want the row's Changed in place", got)
		}
		// counted's SearchNeedsReindex skips updates that keep the title.
		if err := model.Increment(ctx, &asCounted, "views", 1); err != nil {
			t.Fatal(err)
		}
		if got := title(hello.ID, index.Documents[counted]()); got != "Hello World" {
			t.Errorf("after a views update, the counted document has the title %v, want Hello World", got)
		}
		if err := model.Update(ctx, &asCounted, db.Values{"title": "Retitled"}); err != nil {
			t.Fatal(err)
		}
		if got := title(hello.ID, index.Documents[counted]()); got != "Retitled" {
			t.Errorf("after a title update, the counted document has the title %v, want Retitled", got)
		}
	})
}

func TestMutedWritesDontSyncUntilSyncRuns(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := newClient(t, cfg)
		index := searchtest.New(client)
		ctx := client.Context()

		_, _, posts := seed(t, search.Muted(ctx))
		extra := post{UserID: posts[0].UserID, Title: "Muted events", Slug: "muted"}
		if err := model.Create(event.Muted(ctx), &extra); err != nil {
			t.Fatal(err)
		}
		index.AssertNothingIndexed[post]()

		if err := search.Sync(ctx, posts[1]); err != nil {
			t.Fatal(err)
		}
		index.AssertIndexed(posts[1])
		index.AssertNotIndexed(posts[0])

		if err := search.Sync(ctx, model.Query[post]().WhereEq("user_id", posts[0].UserID)); err != nil {
			t.Fatal(err)
		}
		index.AssertIndexed(posts[0])
		index.AssertIndexed(extra)
		index.AssertNotIndexed(posts[2])

		// A query's delete dispatches no events, so Sync removes the rows.
		if _, err := db.Table("searchtest_posts").Where("id", "=", posts[0].ID).Delete(ctx); err != nil {
			t.Fatal(err)
		}
		if err := search.Sync(ctx, []post{posts[0], posts[1]}); err != nil {
			t.Fatal(err)
		}
		index.AssertNotIndexed(posts[0])
		index.AssertIndexed(posts[1])

		// After a bulk delete, the keys are all that's left to sync...
		ids, err := model.Query[post]().WhereEq("user_id", posts[0].UserID).Pluck[int64](ctx, "id")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := model.Query[post]().WhereIn("id", ids).Delete(ctx); err != nil {
			t.Fatal(err)
		}
		if err := search.SyncKeys[post](ctx, ids); err != nil {
			t.Fatal(err)
		}
		index.AssertNotIndexed(posts[1])
		index.AssertNotIndexed(extra)
		if err := search.SyncKeys[post](ctx, []int{int(posts[0].ID)}); err != nil {
			t.Errorf("SyncKeys with []int returned %v, want int keys converted", err)
		}
		want := "search: SyncKeys takes a slice of search_test.post's keys, which are an int64, but got \"7\", a string"
		if err := search.SyncKeys[post](ctx, []string{"7"}); err == nil || err.Error() != want {
			t.Errorf("SyncKeys with []string returned %v, want %q", err, want)
		}
	})
}

func TestAFailedQueuedSyncWaitsBeforeItsRetry(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		cfg.Search.Queue, cfg.Search.Engine = true, "down"
		cfg.Search.DebounceFor = 0
		cfg.Queue.Default = "database"
		jobs := cfg.Queue.Connections["database"]
		jobs.Table = "searchtest_jobs"
		cfg.Queue.Connections["database"] = jobs
		cfg.Queue.Failed.Table = "searchtest_failed_jobs"
		var mu sync.Mutex
		var reported []string
		errs := web.Errors{Report: func(_ context.Context, err error) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, err.Error())
		}}
		client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Errors: errs, Searchable: []any{post{}}, SearchEngines: map[string]search.Engine{"down": down{}}})
		ctx := client.Context()

		row := post{Title: "Down", Slug: "down"}
		if err := model.Create(ctx, &row); err != nil {
			t.Fatal(err)
		}
		bulk := []post{{ID: row.ID}, {ID: row.ID + 1}}
		if err := search.Sync(ctx, bulk); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Table("searchtest_jobs").Update(ctx, db.Values{"available_at": time.Now().Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		// An engine that's down fails every attempt, so a retry without a
		// wait would run again at once...
		before := time.Now().Truncate(time.Second)
		client.Command("queue:work --max-jobs 2").AssertSuccessful()
		var waiting []struct {
			Attempts    int       `json:"attempts"`
			AvailableAt time.Time `json:"available_at"`
		}
		if err := db.Table("searchtest_jobs").Select("attempts", "available_at").GetInto(ctx, &waiting); err != nil {
			t.Fatal(err)
		}
		if len(waiting) != 2 {
			t.Fatalf("the queue holds %d jobs, want the row's sync and the bulk sync waiting to retry", len(waiting))
		}
		for _, job := range waiting {
			if job.Attempts != 1 || job.AvailableAt.Before(before.Add(time.Second)) {
				t.Errorf("a failed sync after 1 attempt is available at %v, want at least a second after %v", job.AvailableAt, before)
			}
		}

		// A retry logs a warning instead of reporting, so one outage is
		// reported once for each sync, when it runs out of tries: the
		// bulk sync's tenth, and the row's last before its 10 minutes
		// end...
		mu.Lock()
		if len(reported) != 0 {
			t.Errorf("the failed attempts reported %q, want nothing before the last", reported)
		}
		mu.Unlock()
		if _, err := db.Table("searchtest_jobs").Update(ctx, db.Values{"attempts": 9, "available_at": time.Now().Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		client.Travel(9*time.Minute + 50*time.Second)
		client.Command("queue:work --max-jobs 2").AssertSuccessful()
		mu.Lock()
		slices.Sort(reported)
		want := []string{
			fmt.Sprintf("search: syncing 2 rows of search_test.post failed on each of its 10 attempts, so the index may not match the database; run `search:import post` once the engine answers: %v", errSearchDown),
			fmt.Sprintf("search: syncing search_test.post %d failed on each of its 10 attempts, so the index may not match the database; run `search:import post` once the engine answers: %v", row.ID, errSearchDown),
		}
		if !slices.Equal(reported, want) {
			t.Errorf("the last attempts reported %q, want %q", reported, want)
		}
		mu.Unlock()
		if n, err := db.Table("searchtest_jobs").Count(ctx); err != nil || n != 0 {
			t.Errorf("the queue holds %d jobs, %v, want none after both syncs failed", n, err)
		}
	})
}

func TestImportAndFlushCommands(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := newClient(t, cfg)

		client.Command("search:import post").AssertSuccessful().AssertErrorOutputContains("The `database` engine searches `search_test.post`'s table, so there's nothing to import.")
		client.Command("search:flush post").AssertSuccessful().AssertErrorOutputContains("The `database` engine keeps no indexes, so there's no index `searchtest_posts` to flush.")
		client.Command("search:import Comment").AssertFailed().AssertErrorOutputContains("search: no searchable model is called `Comment`; the searchable models are search_test.post, search_test.published, search_test.counted")

		index := searchtest.New(client)
		ctx := client.Context()
		_, _, posts := seed(t, search.Muted(ctx))

		client.Command("search:import published").AssertSuccessful().AssertErrorOutputContains("3 `search_test.published` rows imported into index `published_posts`.")
		index.AssertIndexed(published{ID: posts[0].ID})
		index.AssertNotIndexed(published{ID: posts[3].ID})

		client.Command("search:flush published").AssertSuccessful().AssertErrorOutputContains("Index `published_posts` flushed.")
		index.AssertNothingIndexed[published]()
	})
}

func TestQueuedSyncsCollapseAndReadTheLatestRow(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		cfg.Search.Queue = true
		cfg.Queue.Default = "database"
		jobs := cfg.Queue.Connections["database"]
		jobs.Table = "searchtest_jobs"
		cfg.Queue.Connections["database"] = jobs
		cfg.Queue.Failed.Table = "searchtest_failed_jobs"
		client := newClient(t, cfg)
		index := searchtest.New(client)
		ctx := client.Context()

		p := post{Title: "Autosaved", Slug: "autosaved", Published: true}
		if err := model.Create(ctx, &p); err != nil {
			t.Fatal(err)
		}
		for _, title := range []string{"Autosaved again", "Autosaved at last"} {
			if err := model.Update(ctx, &p, db.Values{"title": title}); err != nil {
				t.Fatal(err)
			}
		}
		index.AssertNothingIndexed[post]()
		client.AssertDatabaseCount("searchtest_jobs", 3)

		if _, err := db.Table("searchtest_jobs").Update(ctx, db.Values{"available_at": time.Now()}); err != nil {
			t.Fatal(err)
		}
		client.Command("queue:work --stop-when-empty").AssertSuccessful().AssertErrorOutputContains("laravel.search.sync debounced")

		if got := index.Documents[post](); len(got) != 1 || got[0]["title"] != "Autosaved at last" {
			t.Errorf("the index holds %v, want the post's last title", got)
		}
		client.AssertDatabaseCount("searchtest_failed_jobs", 0)
	})
}

func TestASyncJobWaitsForTheRowsLock(t *testing.T) {
	databaseURL := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: databaseURL}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL = databaseURL
	client := newClient(t, cfg)
	searchtest.New(client)
	ctx := client.Context()
	job, lock := search.SyncJobOf(ctx, "post", int64(7))

	row := cache.Lock(ctx, lock, time.Minute)
	if held, err := row.Acquire(ctx); err != nil || !held {
		t.Fatalf("the lock wasn't acquired: %v", err)
	}
	queuetest.Attempt(t, ctx, job).AssertReleasedAfter(time.Second)

	if _, err := row.Release(ctx); err != nil {
		t.Fatal(err)
	}
	queuetest.Attempt(t, ctx, job).AssertSucceeded()
}
