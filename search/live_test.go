package search_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/search"
	"go.laravel.com/search/meilisearch"
	"go.laravel.com/search/turbopuffer"
	"go.laravel.com/search/typesense"
)

// liveEngines are the engines that the live tests run against: Meilisearch
// and Typesense when LARAVEL_TEST_MEILISEARCH_URL and
// LARAVEL_TEST_TYPESENSE_URL are set, with their keys in
// LARAVEL_TEST_MEILISEARCH_KEY and LARAVEL_TEST_TYPESENSE_KEY, and
// Turbopuffer when TURBOPUFFER_API_KEY is set.
var liveEngines = []struct {
	name      string
	available func() bool
	configure func(cfg *config.Config)
	// engine returns the engine for cfg.
	engine func(cfg *config.Config) search.Engine
	// orders reports whether the engine sorts by an attribute.
	orders bool
}{
	{"meilisearch", func() bool { return os.Getenv("LARAVEL_TEST_MEILISEARCH_URL") != "" }, func(cfg *config.Config) {
		cfg.Search.Meilisearch = config.Meilisearch{Host: os.Getenv("LARAVEL_TEST_MEILISEARCH_URL"), Key: os.Getenv("LARAVEL_TEST_MEILISEARCH_KEY")}
	}, func(cfg *config.Config) search.Engine { return meilisearch.New(cfg.Search.Meilisearch) }, true},
	{"typesense", func() bool { return os.Getenv("LARAVEL_TEST_TYPESENSE_URL") != "" }, func(cfg *config.Config) {
		host, port, _ := strings.Cut(strings.TrimPrefix(os.Getenv("LARAVEL_TEST_TYPESENSE_URL"), "http://"), ":")
		n, _ := strconv.Atoi(port)
		cfg.Search.Typesense = config.Typesense{Host: host, Port: n, Protocol: "http", APIKey: os.Getenv("LARAVEL_TEST_TYPESENSE_KEY")}
	}, func(cfg *config.Config) search.Engine { return typesense.New(cfg.Search.Typesense) }, true},
	{"turbopuffer", func() bool { return os.Getenv("TURBOPUFFER_API_KEY") != "" }, func(cfg *config.Config) {
		cfg.Search.Turbopuffer = config.Turbopuffer{APIKey: os.Getenv("TURBOPUFFER_API_KEY"), Region: "gcp-us-central1"}
	}, func(cfg *config.Config) search.Engine { return turbopuffer.New(cfg.Search.Turbopuffer) }, false},
}

// TestEnginesAnswerSearchesForReal syncs posts to each live engine and
// checks the exact results of its searches. Each run uses an index of its
// own, with a random prefix, and deletes only that index when it ends.
func TestEnginesAnswerSearchesForReal(t *testing.T) {
	for _, engine := range liveEngines {
		t.Run(engine.name, func(t *testing.T) {
			if !engine.available() {
				t.Skip("the engine's URL or key isn't set")
			}
			random := make([]byte, 4)
			_, _ = rand.Read(random)
			prefix := "omega_go_test_" + hex.EncodeToString(random) + "_"

			file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
			conn, err := db.Open(db.Config{URL: file}, drivers...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			createTables(t, conn)
			cfg := laraveltest.Config()
			cfg.Database.URL = file
			cfg.Search.Engine, cfg.Search.Prefix = engine.name, prefix
			engine.configure(cfg)
			client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{post{}}})
			ctx := client.Context()

			// Delete the one index this run creates, even when it fails, with
			// a context that outlives the test's...
			t.Cleanup(func() {
				if err := engine.engine(cfg).DeleteIndex(context.WithoutCancel(ctx), prefix+"searchtest_posts"); err != nil {
					t.Errorf("couldn't delete the index %s: %v", prefix+"searchtest_posts", err)
				}
			})
			client.Command("search:index").AssertSuccessful().AssertErrorOutputContains("Index `" + prefix + "searchtest_posts` is up to date.")
			client.Command("search:index").AssertSuccessful()
			_, _, posts := seed(t, ctx)

			published := search.Query[post]("carbonara").WhereEq("published", true)
			eventually(t, ctx, "the published posts about carbonara", published, []string{"Carbonara at home", "Weeknight dinners"})
			eventually(t, ctx, "Abigail's posts about carbonara", search.Query[post]("carbonara").WhereIn("user_id", []int64{posts[2].UserID}), []string{"Draft about carbonara", "Weeknight dinners"})
			eventually(t, ctx, "the posts about carbonara but post 2", search.Query[post]("carbonara").WhereNotIn("id", []int64{posts[1].ID}), []string{"Draft about carbonara", "Weeknight dinners"})
			eventually(t, ctx, "the post whose slug is carbonara", search.Query[post]("carbonara").WhereEq("slug", "carbonara"), []string{"Carbonara at home"})
			eventually(t, ctx, "the posts about eggs", search.Query[post]("eggs"), []string{"Carbonara at home"})
			if engine.orders {
				eventually(t, ctx, "the posts about carbonara, newest first", search.Query[post]("carbonara").OrderByDesc("created_at"), []string{"Draft about carbonara", "Weeknight dinners", "Carbonara at home"})
			}

			page, err := search.Query[post]("carbonara").Paginate(ctx, pagination.Page{Number: 2, Size: 2})
			if err != nil {
				t.Fatal(err)
			}
			if page.Total() != 3 || len(page.Items()) != 1 {
				t.Errorf("page 2 has %d of %d posts, want the last of the 3 that mention carbonara", len(page.Items()), page.Total())
			}

			if err := model.Update(ctx, &posts[1], db.Values{"title": "Pasta at home"}); err != nil {
				t.Fatal(err)
			}
			if err := model.Delete(ctx, &posts[2]); err != nil {
				t.Fatal(err)
			}
			// Post 2's slug still starts with carbonara, and post 3 is gone...
			eventually(t, ctx, "the published posts about carbonara after the edits", published, []string{"Pasta at home"})
			eventually(t, ctx, "the posts about pasta", search.Query[post]("pasta"), []string{"Pasta at home"})

			client.Command("search:flush post").AssertSuccessful()
			eventually(t, ctx, "the posts about hello after the flush", search.Query[post]("hello"), []string{})
			client.Command("search:import post").AssertSuccessful().AssertErrorOutputContains("3 `search_test.post` rows imported into index `" + prefix + "searchtest_posts`.")
			eventually(t, ctx, "the posts about hello after the import", search.Query[post]("hello"), []string{"Hello World"})
		})
	}
}

// eventually fails t unless the titles that s finds become want, in order,
// within 30 seconds, as an engine that indexes in the background catches
// up.
func eventually(t *testing.T, ctx context.Context, what string, s *search.Builder[post], want []string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		found, err := s.Get(ctx)
		got := []string{}
		for _, p := range found {
			got = append(got, p.Title)
		}
		if err == nil && slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s are %q with %v, want %q", what, got, err, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
