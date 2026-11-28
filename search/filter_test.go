package search_test

import (
	"context"
	"crypto/rand"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/search"
	"go.laravel.com/searchtest"
)

// task has an optional rating, so its filters meet null.
type task struct {
	ID        int64     `json:"id"`
	TeamID    int64     `json:"team_id" search:"filter"`
	OwnerID   int64     `json:"owner_id" search:"filter"`
	Title     string    `json:"title" search:"text"`
	Category  string    `json:"category" search:"filter"`
	Rating    *int64    `json:"rating" search:"filter"`
	DueAt     time.Time `json:"due_at" search:"filter"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (task) TableName() string { return "searchtest_tasks" }

func createTasks(t *testing.T, conn *db.DB) {
	t.Helper()
	schema := conn.Schema()
	if err := schema.DropIfExists(t.Context(), "searchtest_tasks"); err != nil {
		t.Fatal(err)
	}
	if err := schema.Create(t.Context(), "searchtest_tasks", func(table *db.Blueprint) {
		table.ID()
		table.BigInteger("team_id")
		table.BigInteger("owner_id")
		table.String("title")
		table.String("category")
		table.BigInteger("rating").Nullable()
		table.Timestamp("due_at")
		table.Timestamps()
	}); err != nil {
		t.Fatal(err)
	}
}

func seedTasks(t *testing.T, ctx context.Context) {
	t.Helper()
	rating := func(n int64) *int64 { return &n }
	for i, row := range []task{
		{TeamID: 1, OwnerID: 5, Title: "Grind coffee task", Category: "coffee", Rating: rating(5)},
		{TeamID: 1, OwnerID: 5, Title: "Brew tea task", Category: "tea"},
		{TeamID: 2, OwnerID: 7, Title: "Coffee review task", Category: "coffee", Rating: rating(3)},
		{TeamID: 1, OwnerID: 7, Title: "Write notes task", Category: "notes", Rating: rating(1)},
	} {
		row.DueAt = time.Date(2026, 11, 1+i, 0, 0, 0, 0, time.UTC)
		if err := model.Create(ctx, &row); err != nil {
			t.Fatal(err)
		}
	}
}

// filterCase is a search of the seeded tasks and the titles it finds. A
// search with null names the engines that refuse to filter by null.
type filterCase struct {
	name  string
	query *search.Builder[task]
	want  []string
	null  bool
}

func filterCases() []filterCase {
	tasks := search.Query[task]("task")
	return []filterCase{
		{"team 1 and coffee or owner 7", tasks.WhereEq("team_id", 1).Where(search.Or(search.Eq("category", "coffee"), search.Eq("owner_id", 7))), []string{"Grind coffee task", "Write notes task"}, false},
		{"not coffee", tasks.Where(search.Not(search.Eq("category", "coffee"))), []string{"Brew tea task", "Write notes task"}, false},
		{"rating isn't 5", tasks.WhereNe("rating", 5), []string{"Coffee review task", "Write notes task"}, false},
		{"rating not in 1", tasks.WhereNotIn("rating", []int64{1}), []string{"Coffee review task", "Grind coffee task"}, false},
		{"not rated 5 or tea", tasks.Where(search.Not(search.Or(search.Eq("rating", 5), search.Eq("category", "tea")))), []string{"Coffee review task", "Write notes task"}, false},
		{"not rated below 3", tasks.Where(search.Not(search.Lt("rating", 3))), []string{"Coffee review task", "Grind coffee task"}, false},
		{"rated 2 to 4", tasks.Where(search.And(search.Ge("rating", 2), search.Lt("rating", 5))), []string{"Coffee review task"}, false},
		{"due after an RFC 3339 time", tasks.WhereGt("due_at", "2026-11-02T00:00:00Z"), []string{"Coffee review task", "Write notes task"}, false},
		{"due before a time.Time", tasks.WhereLt("due_at", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)), []string{"Grind coffee task"}, false},
		{"unrated", tasks.WhereEq("rating", nil), []string{"Brew tea task"}, true},
		{"rated", tasks.WhereNe("rating", nil), []string{"Coffee review task", "Grind coffee task", "Write notes task"}, true},
		{"unrated or notes", tasks.Where(search.Or(search.Eq("rating", nil), search.Eq("category", "notes"))), []string{"Brew tea task", "Write notes task"}, true},
	}
}

func taskTitles(tasks []task) []string {
	out := []string{}
	for _, row := range tasks {
		out = append(out, row.Title)
	}
	slices.Sort(out)

	return out
}

func TestFiltersGroupAndTreatNullAsSQLDoes(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		createTasks(t, conn)
		client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{task{}}})
		ctx := client.Context()
		seedTasks(t, ctx)

		for _, test := range filterCases() {
			found, err := test.query.Get(ctx)
			if got := taskTitles(found); err != nil || !slices.Equal(got, test.want) {
				t.Errorf("%s found %q (%v), want %q", test.name, got, err, test.want)
			}
		}

		// The fake keeps the same documents, and filters them the same way...
		searchtest.New(client)
		client.Command("search:import task").AssertSuccessful()
		for _, test := range filterCases() {
			found, err := test.query.Get(ctx)
			if got := taskTitles(found); err != nil || !slices.Equal(got, test.want) {
				t.Errorf("the fake's %s found %q (%v), want %q", test.name, got, err, test.want)
			}
		}
	})
}

func TestFilterValuesMustFitTheirField(t *testing.T) {
	file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTasks(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL = file
	ctx := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{task{}}}).Context()
	tasks := search.Query[task]("task")

	for name, test := range map[string]struct {
		query *search.Builder[task]
		want  string
	}{
		"text for a time": {tasks.WhereGt("due_at", "yesterday"), "search: a filter compares `due_at` of `search_test.task` with \"yesterday\", a string, but `due_at` is a time.Time field; pass a time.Time or an RFC 3339 string, such as \"2026-11-28T09:00:00Z\""},
		"bool for an int": {tasks.WhereEq("team_id", true), "search: a filter compares `team_id` of `search_test.task` with true, a bool, but `team_id` is an int64 field; pass an integer"},
		"text in a list":  {tasks.WhereIn("owner_id", []string{"5"}), "search: a filter compares `owner_id` of `search_test.task` with \"5\", a string, but `owner_id` is an int64 field; pass an integer"},
		"int for text":    {tasks.Where(search.Or(search.Eq("owner_id", 5), search.Eq("category", 3))), "search: a filter compares `category` of `search_test.task` with 3, an int, but `category` is a string field; pass a string"},
		"nil range":       {tasks.WhereLt("rating", nil), "search: a filter compares `rating` with nil by <; use search.Eq(\"rating\", nil) or search.Ne(\"rating\", nil) to keep the models whose `rating` is null, or isn't"},
		"empty Or":        {tasks.Where(search.Or()), "search: Or needs at least one filter, and it has none"},
		"untagged in Not": {tasks.Where(search.Not(search.Eq("title", "x"))), "search: a search of `search_test.task` can't filter on `title`, which isn't tagged `search:\"filter\"`; add `filter` to the search tag of `search_test.task`'s `Title` field"},
	} {
		if _, err := test.query.Get(ctx); err == nil || err.Error() != test.want {
			t.Errorf("%s returned %v, want %q", name, err, test.want)
		}
	}
}

// TestEnginesFilterForReal checks the filter cases on each live engine, which
// refuse text ranges and, on Typesense, null filters.
func TestEnginesFilterForReal(t *testing.T) {
	for _, engine := range liveEngines {
		t.Run(engine.name, func(t *testing.T) {
			if !engine.available() {
				t.Skip("the engine's URL or key isn't set, or Turbopuffer runs without -v")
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
			createTasks(t, conn)
			cfg := laraveltest.Config()
			cfg.Database.URL = file
			cfg.Search.Engine, cfg.Search.Prefix = engine.name, prefix
			engine.configure(cfg)
			client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{task{}}})
			ctx := client.Context()
			cleanUp(t, ctx, engine.name, engine.engine(cfg), prefix+"searchtest_tasks")
			client.Command("search:index").AssertSuccessful()
			seedTasks(t, ctx)

			for _, test := range filterCases() {
				if test.null && engine.name == "typesense" {
					if _, err := test.query.Get(ctx); err == nil || !strings.Contains(err.Error(), "Typesense can't filter `rating` of collection "+prefix+"searchtest_tasks by null") {
						t.Errorf("%s returned %v, want Typesense's null error", test.name, err)
					}
					continue
				}
				eventuallySorted(t, ctx, test.name, test.query, test.want)
			}
			_, err = search.Query[task]("task").WhereGt("category", "a").Get(ctx)
			if refuses := engine.name != "turbopuffer"; refuses != (err != nil && strings.Contains(err.Error(), "only for equality")) {
				t.Errorf("a text range returned %v", err)
			}
		})
	}
}

// eventuallySorted waits until the search finds want, in any order.
func eventuallySorted(t *testing.T, ctx context.Context, what string, s *search.Builder[task], want []string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		found, err := s.Get(ctx)
		got := taskTitles(found)
		if err == nil && slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s found %q with %v, want %q", what, got, err, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// code is a key that marshals to text, as a UUID does.
type code [4]byte

func (c code) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(c[:])), nil }

func (c *code) UnmarshalText(text []byte) error {
	if len(text) != 8 {
		return fmt.Errorf("a code has 8 hex digits, but %q has %d", text, len(text))
	}
	_, err := hex.Decode(c[:], text)
	return err
}

func (c code) Value() (driver.Value, error) { return hex.EncodeToString(c[:]), nil }

func (c *code) Scan(src any) error {
	switch src := src.(type) {
	case string:
		return c.UnmarshalText([]byte(src))
	case []byte:
		return c.UnmarshalText(src)
	}
	return fmt.Errorf("can't scan %T into a code", src)
}

// ticket has a key that readers type to find it.
type ticket struct {
	ID        code      `json:"id" search:"text"`
	Subject   string    `json:"subject" search:"text"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (ticket) TableName() string { return "searchtest_tickets" }

func TestAKeyThatMarshalsToTextMatchesWhenTyped(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		if err := conn.Schema().DropIfExists(t.Context(), "searchtest_tickets"); err != nil {
			t.Fatal(err)
		}
		if err := conn.Schema().Create(t.Context(), "searchtest_tickets", func(table *db.Blueprint) {
			table.String("id").Primary()
			table.String("subject")
			table.Timestamps()
		}); err != nil {
			t.Fatal(err)
		}
		client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{ticket{}}})
		ctx := client.Context()
		for _, row := range []ticket{{ID: code{0x0a, 0x0b, 0x0c, 0x0d}, Subject: "Printer jammed"}, {ID: code{0x01, 0x02, 0x03, 0x04}, Subject: "Login fails"}} {
			if err := model.Create(ctx, &row); err != nil {
				t.Fatal(err)
			}
		}

		for terms, want := range map[string][]string{"0a0b0c0d": {"Printer jammed"}, "login": {"Login fails"}, "0a0b": {}} {
			found, err := search.Query[ticket](terms).Get(ctx)
			got := []string{}
			for _, row := range found {
				got = append(got, row.Subject)
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("searching %q found %q, %v, want %q", terms, got, err, want)
			}
		}
	})
}
