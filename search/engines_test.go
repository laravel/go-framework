package search_test

import (
	"context"
	"encoding/json/v2"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/search"
	"go.laravel.com/searchtest"
)

// engineClient returns a test client of an application on SQLite that
// configure points at a search engine, with a fake HTTP client that answers
// each request with route.
func engineClient(t *testing.T, configure func(cfg *config.Config), route func(req *httpclienttest.Request) httpclienttest.Answer) (*laraveltest.Client, *httpclienttest.Fake) {
	t.Helper()
	file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL = file
	configure(cfg)
	client := newClient(t, cfg)

	return client, httpclienttest.New(client).PreventStrayRequests().Respond("*", httpclienttest.AnswerFunc(route))
}

// sent returns the requests that f recorded whose method and URL path are
// route, such as "POST /indexes/posts/search".
func sent(f *httpclienttest.Fake, route string) []*httpclienttest.Request {
	var matching []*httpclienttest.Request
	for _, req := range f.Sent() {
		if routeOf(req) == route {
			matching = append(matching, req)
		}
	}

	return matching
}

func routeOf(req *httpclienttest.Request) string {
	u, _ := url.Parse(req.URL)

	return req.Method + " " + u.Path
}

// assertJSON fails t unless the JSON body equals want, whatever the order
// of its objects' members.
func assertJSON(t *testing.T, what string, body []byte, want string) {
	t.Helper()
	var got, expected any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("%s isn't JSON: %v: %s", what, err, body)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("the expected %s isn't JSON: %v", what, err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("%s is\n%s\nwant\n%s", what, body, want)
	}
}

var seededAt = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC).Unix()

// searchedTitles returns the titles of posts in order, and fails t on err.
func searchedTitles(t *testing.T, posts []post, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	titles := []string{}
	for _, p := range posts {
		titles = append(titles, p.Title)
	}

	return titles
}

func TestMeilisearchWritesTaggedFieldsAndTranslatesSearches(t *testing.T) {
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test/", Key: "secret"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		switch routeOf(req) {
		case "POST /indexes/searchtest_posts/search":
			// The index is behind the database: it still holds post 99.
			return httpclienttest.JSON(map[string]any{"hits": []any{map[string]any{"id": 3}, map[string]any{"id": 99}, map[string]any{"id": 2}}, "totalHits": 3, "facetDistribution": map[string]any{"user_id": map[string]any{"1": 1, "2": 1}}})
		case "GET /indexes/searchtest_posts", "GET /indexes/published_posts", "GET /indexes/counted_posts":
			return httpclienttest.JSON(map[string]any{"message": "Index not found.", "code": "index_not_found"}).WithStatus(404)
		case "GET /indexes/searchtest_posts/settings/ranking-rules", "GET /indexes/published_posts/settings/ranking-rules", "GET /indexes/counted_posts/settings/ranking-rules":
			return httpclienttest.JSON([]string{"words", "typo", "proximity", "attributeRank", "sort", "wordPosition", "exactness"})
		}
		return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202)
	})
	ctx := client.Context()
	_, _, posts := seed(t, ctx)

	upserts := sent(http, "POST /indexes/searchtest_posts/documents")
	if len(upserts) != 4 {
		t.Fatalf("sent %d upserts, want one for each of the 4 posts", len(upserts))
	}
	if upserts[0].URL != "http://meili.test/indexes/searchtest_posts/documents?primaryKey=id" || !upserts[0].HasHeader("Authorization", "Bearer secret") {
		t.Errorf("sent the first upsert to %s with %v, want the primary key and the API key", upserts[0].URL, upserts[0].Header)
	}
	assertJSON(t, "the first upsert", upserts[0].Body, `[{"id":1,"user_id":1,"title":"Hello World","slug":"hello-world","body":"A first post.","published":true,"created_at":`+itoa(seededAt)+`}]`)

	if err := model.Delete(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	deletes := sent(http, "POST /indexes/searchtest_posts/documents/delete-batch")
	if len(deletes) != 1 {
		t.Fatalf("sent %d deletes, want 1", len(deletes))
	}
	assertJSON(t, "the delete", deletes[0].Body, `[1]`)

	found, err := search.Query[post]("carbonara").
		WhereEq("published", true).
		WhereIn("user_id", []int64{1, 2}).
		WhereGe("created_at", time.Unix(seededAt, 0)).
		WhereNe("slug", `say "hi" \ now`).
		OrderByDesc("created_at").
		Limit(20).
		With("user").
		Get(ctx)
	if got := searchedTitles(t, found, err); !slices.Equal(got, []string{"Weeknight dinners", "Carbonara at home"}) {
		t.Errorf("found %q, want the engine's order without post 99, whose row is gone", got)
	}
	if found[0].User == nil || found[0].User.Name != "Abigail" {
		t.Errorf("the first post's user is %v, want Abigail, whom With loads", found[0].User)
	}
	searches := sent(http, "POST /indexes/searchtest_posts/search")
	assertJSON(t, "the search", searches[0].Body, `{"q":"carbonara","filter":"published=true AND user_id IN [1, 2] AND created_at>=`+itoa(seededAt)+` AND slug!=\"say \\\"hi\\\" \\\\ now\"","sort":["created_at:desc"],"page":1,"hitsPerPage":20}`)

	page, err := search.Query[post]("carbonara").Paginate(ctx, pagination.Page{Number: 2, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total() != 3 {
		t.Errorf("the page counts %d matches, want Meilisearch's totalHits, 3", page.Total())
	}
	if _, err := search.Query[post]("carbonara").SimplePaginate(ctx, pagination.Page{Number: 2, Size: 2}); err != nil {
		t.Fatal(err)
	}
	searches = sent(http, "POST /indexes/searchtest_posts/search")
	assertJSON(t, "the page's search", searches[1].Body, `{"q":"carbonara","page":2,"hitsPerPage":2}`)
	assertJSON(t, "the simple page's search", searches[2].Body, `{"q":"carbonara","offset":2,"limit":3}`)

	keys, err := search.Query[post]("carbonara").Keys(ctx)
	if err != nil || !slices.Equal(keys, []any{int64(3), int64(99), int64(2)}) {
		t.Errorf("Keys returned %v and %v, want the engine's keys as int64s", keys, err)
	}

	raw, err := search.Query[post]("carbonara").Options(map[string]any{"facets": []string{"user_id"}, "hitsPerPage": 5}).Raw(ctx)
	if err != nil || raw["facetDistribution"] == nil {
		t.Errorf("Raw returned %v and %v, want Meilisearch's answer with its facets", raw, err)
	}
	searches = sent(http, "POST /indexes/searchtest_posts/search")
	assertJSON(t, "the search with options", searches[len(searches)-1].Body, `{"q":"carbonara","facets":["user_id"],"page":1,"hitsPerPage":5}`)

	client.Command("search:index").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
	created := sent(http, "POST /indexes")
	assertJSON(t, "the index", created[0].Body, `{"uid":"searchtest_posts","primaryKey":"id"}`)
	settings := sent(http, "PATCH /indexes/searchtest_posts/settings")
	if len(settings) != 1 {
		t.Fatalf("sent %d settings for searchtest_posts, want 1", len(settings))
	}
	assertJSON(t, "the settings", settings[0].Body, `{"searchableAttributes":["title","id","slug","body"],"filterableAttributes":["id","user_id","slug","published","created_at"],"sortableAttributes":["id","created_at"],"rankingRules":["sort","words","typo","proximity","attributeRank","wordPosition","exactness"]}`)

	client.Command("search:flush post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` flushed.")
	client.Command("search:delete-index searchtest_posts").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` deleted.")
	if len(sent(http, "DELETE /indexes/searchtest_posts/documents")) != 1 || len(sent(http, "DELETE /indexes/searchtest_posts")) != 1 {
		t.Errorf("flush and delete-index sent %v", http.Sent())
	}
}

func TestTypesenseCreatesTheCollectionOnTheFirstWriteAndTranslatesSearches(t *testing.T) {
	var exists atomic.Bool
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "typesense"
		cfg.Search.Typesense = config.Typesense{Host: "typesense.test", Port: 8108, Protocol: "http", APIKey: "xyz"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		switch routeOf(req) {
		case "POST /collections/searchtest_posts/documents/import":
			if !exists.Load() {
				return httpclienttest.JSON(map[string]any{"message": "Not Found"}).WithStatus(404)
			}
			return httpclienttest.Text(`{"success":true}`)
		case "POST /collections":
			exists.Store(true)
			return httpclienttest.JSON(map[string]any{}).WithStatus(201)
		case "GET /collections/searchtest_posts/documents/search":
			return httpclienttest.JSON(map[string]any{"found": 3, "hits": []any{
				map[string]any{"document": map[string]any{"id": "3"}},
				map[string]any{"document": map[string]any{"id": "99"}},
				map[string]any{"document": map[string]any{"id": "2"}},
			}})
		case "GET /collections/searchtest_posts":
			// The title gained a facet, and created_at is new...
			return httpclienttest.JSON(map[string]any{"name": "searchtest_posts", "fields": []any{
				map[string]any{"name": "user_id", "type": "int64", "facet": true, "sort": false, "optional": false, "index": true},
				map[string]any{"name": "title", "type": "string", "facet": true, "sort": false, "optional": false, "index": true},
				map[string]any{"name": "slug", "type": "string", "facet": true, "sort": false, "optional": false},
				map[string]any{"name": "body", "type": "string", "facet": false, "sort": false, "optional": false},
				map[string]any{"name": "published", "type": "bool", "facet": true, "sort": false, "optional": false},
			}})
		case "GET /collections/published_posts", "GET /collections/counted_posts":
			return httpclienttest.JSON(map[string]any{"message": "Not Found"}).WithStatus(404)
		}
		return httpclienttest.JSON(map[string]any{})
	})
	ctx := client.Context()
	_, _, posts := seed(t, ctx)

	imports := sent(http, "POST /collections/searchtest_posts/documents/import")
	if len(imports) != 5 || !strings.HasSuffix(imports[0].URL, "/collections/searchtest_posts/documents/import?action=upsert") || !imports[0].HasHeader("X-TYPESENSE-API-KEY", "xyz") {
		t.Fatalf("sent %d imports, want the first post's twice, around the collection's creation, then one for each other post", len(imports))
	}
	assertJSON(t, "the first import", imports[1].Body, `{"id":"1","user_id":1,"title":"Hello World","slug":"hello-world","body":"A first post.","published":true,"created_at":`+itoa(seededAt)+`}`)
	schema := `{"name":"searchtest_posts","fields":[
		{"name":"user_id","type":"int64","facet":true,"sort":false,"optional":false},
		{"name":"title","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"slug","type":"string","facet":true,"sort":false,"optional":false},
		{"name":"body","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"published","type":"bool","facet":true,"sort":false,"optional":false},
		{"name":"created_at","type":"int64","facet":true,"sort":true,"optional":false}]}`
	assertJSON(t, "the collection", sent(http, "POST /collections")[0].Body, schema)

	if err := model.Delete(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	deletes := sent(http, "DELETE /collections/searchtest_posts/documents")
	if len(deletes) != 1 || query(deletes[0])["filter_by"] != "id:=[`1`]" {
		t.Errorf("sent the deletes %v, want one that filters by the id `1`", deletes)
	}

	found, err := search.Query[post]("carbonara").
		WhereEq("published", true).
		WhereIn("user_id", []int64{1, 2}).
		WhereGe("created_at", time.Unix(seededAt, 0)).
		WhereNe("slug", `say "hi" \ now`).
		WhereNotIn("id", []int64{4}).
		OrderByDesc("created_at").
		Limit(20).
		Get(ctx)
	if got := searchedTitles(t, found, err); !slices.Equal(got, []string{"Weeknight dinners", "Carbonara at home"}) {
		t.Errorf("found %q, want the engine's order without post 99, whose row is gone", got)
	}
	want := map[string]string{
		"q": "carbonara", "query_by": "title,slug,body", "query_by_weights": "3,1,1",
		"filter_by": "published:=true && user_id:=[1, 2] && created_at:>=" + itoa(seededAt) + " && slug:!=`say \"hi\" \\ now` && id:!=[`4`]",
		"sort_by":   "created_at:desc", "page": "1", "per_page": "20",
	}
	if got := query(sent(http, "GET /collections/searchtest_posts/documents/search")[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("searched with %v, want %v", got, want)
	}

	// Without a limit, Get asks for the first 1,000 matches, 250 at a time,
	// and stops when a page has fewer.
	if _, err := search.Query[post]("carbonara").Get(ctx); err != nil {
		t.Fatal(err)
	}
	searches := sent(http, "GET /collections/searchtest_posts/documents/search")
	if len(searches) != 2 || query(searches[1])["per_page"] != "250" || query(searches[1])["page"] != "1" {
		t.Errorf("Get without a limit sent %d searches, the last with %v", len(searches)-1, query(searches[len(searches)-1]))
	}

	for _, test := range []struct {
		search *search.Builder[post]
		want   string
	}{
		{search.Query[post]("carbonara").OrderBy("id"), "search: Typesense keeps the key of collection searchtest_posts as each document's id, which it can't sort by; sort by a field tagged `sort`, such as `created_at`"},
		{search.Query[post]("carbonara").WhereGt("id", 1), "search: Typesense keeps the key of collection searchtest_posts as each document's id, which it compares only as text; filter the key with WhereEq, WhereNe, WhereIn, or WhereNotIn"},
		{search.Query[post]("carbonara").WhereEq("slug", "a`b"), "search: Typesense can't filter by \"a`b\", because it has no way to escape its backtick"},
	} {
		if _, err := test.search.Get(ctx); err == nil || err.Error() != test.want {
			t.Errorf("the search returned %v, want %q", err, test.want)
		}
	}

	client.Command("search:index").AssertSuccessful()
	patches := sent(http, "PATCH /collections/searchtest_posts")
	if len(patches) != 1 {
		t.Fatalf("sent %d changes to searchtest_posts, want 1", len(patches))
	}
	assertJSON(t, "the collection's changes", patches[0].Body, `{"fields":[
		{"name":"title","drop":true},
		{"name":"title","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"created_at","type":"int64","facet":true,"sort":true,"optional":false}]}`)

	client.Command("search:flush post").AssertSuccessful()
	if len(sent(http, "DELETE /collections/searchtest_posts")) != 1 {
		t.Errorf("flush sent %v, want the collection's deletion", http.Sent())
	}
}

func TestTurbopufferRanksByBM25AndCountsTheMatches(t *testing.T) {
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "turbopuffer"
		cfg.Search.Turbopuffer = config.Turbopuffer{APIKey: "tpuf_test", Region: "gcp-us-central1"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if routeOf(req) == "POST /v2/namespaces/searchtest_posts/query" {
			if strings.Contains(string(req.Body), "aggregate_by") {
				return httpclienttest.JSON(map[string]any{"aggregations": map[string]any{"count": 3}})
			}
			return httpclienttest.JSON(map[string]any{"rows": []any{
				map[string]any{"id": 3, "$dist": 1.5},
				map[string]any{"id": 99, "$dist": 1.2},
				map[string]any{"id": 2, "$dist": 0.9},
			}})
		}
		return httpclienttest.JSON(map[string]any{"status": "OK"})
	})
	ctx := client.Context()
	_, _, posts := seed(t, ctx)

	writes := sent(http, "POST /v2/namespaces/searchtest_posts")
	if len(writes) != 4 || writes[0].URL != "https://gcp-us-central1.turbopuffer.com/v2/namespaces/searchtest_posts" || !writes[0].HasHeader("Authorization", "Bearer tpuf_test") {
		t.Fatalf("sent %d writes, want one for each of the 4 posts to the region's API with the key", len(writes))
	}
	schema := `{"id":"uint","user_id":"int","title":{"type":"string","full_text_search":true},"slug":{"type":"string","full_text_search":true,"filterable":true},"body":{"type":"string","full_text_search":true},"published":"bool","created_at":"int"}`
	assertJSON(t, "the first write", writes[0].Body, `{"upsert_rows":[{"id":1,"user_id":1,"title":"Hello World","slug":"hello-world","body":"A first post.","published":true,"created_at":`+itoa(seededAt)+`}],"schema":`+schema+`}`)

	if err := model.Delete(ctx, &posts[0]); err != nil {
		t.Fatal(err)
	}
	writes = sent(http, "POST /v2/namespaces/searchtest_posts")
	assertJSON(t, "the delete", writes[len(writes)-1].Body, `{"deletes":[1]}`)

	page, err := search.Query[post]("carbonara").WhereEq("published", true).WhereIn("id", []int64{2, 3, 99}).Paginate(ctx, pagination.Page{Number: 1, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := searchedTitles(t, page.Items(), nil); !slices.Equal(got, []string{"Weeknight dinners"}) || page.Total() != 3 {
		t.Errorf("the page has %q of %d, want the first two rows' posts, without post 99, of the 3 that match", got, page.Total())
	}
	queries := sent(http, "POST /v2/namespaces/searchtest_posts/query")
	filters := `["And",[["published","Eq",true],["id","In",[2,3,99]]]]`
	assertJSON(t, "the query", queries[0].Body, `{"rank_by":["Sum",[["Product",3,["title","BM25","carbonara"]],["slug","BM25","carbonara"],["body","BM25","carbonara"]]],"filters":`+filters+`,"limit":2}`)
	assertJSON(t, "the count", queries[1].Body, `{"aggregate_by":{"count":["Count"]},"filters":["And",[`+filters+`,["Or",[["title","ContainsAnyToken","carbonara"],["slug","ContainsAnyToken","carbonara"],["body","ContainsAnyToken","carbonara"]]]]]}`)

	second, err := search.Query[post]("carbonara").Get(ctx)
	if got := searchedTitles(t, second, err); !slices.Equal(got, []string{"Weeknight dinners", "Carbonara at home"}) {
		t.Errorf("found %q", got)
	}
	queries = sent(http, "POST /v2/namespaces/searchtest_posts/query")
	assertJSON(t, "the query without a limit", queries[len(queries)-1].Body, `{"rank_by":["Sum",[["Product",3,["title","BM25","carbonara"]],["slug","BM25","carbonara"],["body","BM25","carbonara"]]],"limit":1000}`)

	if _, err := search.Query[post]("carbonara").OrderByDesc("created_at").Get(ctx); err == nil || err.Error() != "search: Turbopuffer can't order a search of namespace searchtest_posts by `created_at`; every search has terms, and Turbopuffer ranks a query by its text or by one attribute, not both, so remove OrderBy, or use another engine" {
		t.Errorf("the ordered search returned %v", err)
	}
	if _, err := search.Query[post]("carbonara").Paginate(ctx, pagination.Page{Number: 1001, Size: 10}); err == nil || !strings.Contains(err.Error(), "Turbopuffer returns the first 10000 matches of a search, and this search of namespace searchtest_posts asks for matches up to 10010") {
		t.Errorf("the page past 10,000 returned %v", err)
	}

	client.Command("search:index").AssertSuccessful()
	writes = sent(http, "POST /v2/namespaces/searchtest_posts")
	assertJSON(t, "the index's schema", writes[len(writes)-1].Body, `{"create_namespace":true,"schema":`+schema+`}`)

	client.Command("search:flush post").AssertSuccessful()
	var deleted []string
	for _, req := range http.Sent() {
		if req.Method == "DELETE" {
			deleted = append(deleted, req.URL)
		}
	}
	if !slices.Equal(deleted, []string{"https://gcp-us-central1.turbopuffer.com/v2/namespaces/searchtest_posts"}) {
		t.Errorf("flush deleted %q, want only the namespace searchtest_posts", deleted)
	}
}

func TestSearchEngineIsChosenByName(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Search.Engine = "algolia"
	_, err := laravel.New(laravel.Options{Config: cfg, Searchable: []any{post{}}})
	if want := `search: SEARCH_ENGINE is set to "algolia", which isn't a search engine: use database, discard, meilisearch, turbopuffer, typesense, or an engine in laravel.Options.SearchEngines`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New returned %v, want an error containing %q", err, want)
	}

	engine := &recorder{}
	file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	cfg.Database.URL = file
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{post{}}, SearchEngines: map[string]search.Engine{"algolia": engine}})
	seed(t, client.Context())
	if n := engine.documents.Load(); n != 4 {
		t.Errorf("the custom engine received %d documents, want the 4 posts", n)
	}
	if got, err := search.Query[post]("carbonara").Get(client.Context()); err != nil || len(got) != 0 {
		t.Errorf("the search returned %v and %v, want no posts from an engine that keeps none", got, err)
	}
}

// recorder is a custom engine that counts the documents it's given, and
// otherwise discards them.
type recorder struct {
	search.Discard
	documents atomic.Int64
}

func (r *recorder) Upsert(_ context.Context, _ *search.Index, documents []search.Document) error {
	r.documents.Add(int64(len(documents)))
	return nil
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

// query returns the query parameters of req.
func query(req *httpclienttest.Request) map[string]string {
	u, _ := url.Parse(req.URL)
	params := map[string]string{}
	for name, values := range u.Query() {
		params[name] = values[0]
	}

	return params
}

// article is a post whose documents hold its author's name, which isn't one
// of its columns.
type article struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Title     string    `json:"title"`
	Slug      string    `json:"slug"`
	Body      string    `json:"body"`
	Published bool      `json:"published"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	User      *author   `json:"user,omitzero" model:"belongs_to,foreign_key=user_id"`
}

type articleDocument struct {
	Title  string `search:"text,weight=2"`
	Author string `search:"text,filter"`
	UserID int64  `search:"filter"`
}

func (article) TableName() string   { return "searchtest_posts" }
func (article) SearchIndex() string { return "articles" }

func (article) SearchIndexed(q *model.Builder[article]) *model.Builder[article] {
	return q.WhereEq("published", true).With("user")
}

func (a article) SearchDocument(ctx context.Context) (articleDocument, error) {
	return articleDocument{Title: a.Title, Author: a.User.Name, UserID: a.UserID}, nil
}

func TestDocumentStructsHoldTheFieldsTheyTag(t *testing.T) {
	file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL = file
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{article{}}})
	ctx := client.Context()
	taylor := author{Name: "Taylor"}
	if err := model.Create(ctx, &taylor); err != nil {
		t.Fatal(err)
	}
	a := article{UserID: taylor.ID, Title: "Carbonara at home", Published: true}
	if err := model.Create(ctx, &a); err != nil {
		t.Fatal(err)
	}

	// The database engine searches the document's fields that are columns.
	found, err := search.Query[article]("carbonara").WhereEq("user_id", taylor.ID).Get(ctx)
	if err != nil || len(found) != 1 {
		t.Fatalf("found %v and %v, want the article by its title", found, err)
	}
	if _, err := search.Query[article]("carbonara").WhereEq("author", "Taylor").Get(ctx); err == nil || err.Error() != "search: the `database` engine searches `search_test.article`'s table, which has no column `author` for `search_test.articleDocument`'s `Author` field; filter and sort by fields that are columns of `search_test.article`, or set SEARCH_ENGINE to an engine that keeps an index" {
		t.Errorf("the filter on the author returned %v", err)
	}
	if _, err := search.Query[article]("carbonara").WhereEq("published", true).Get(ctx); err == nil || err.Error() != "search: `search_test.articleDocument` has no column `published`" {
		t.Errorf("the filter on a column the document doesn't have returned %v", err)
	}

	// An index's documents hold the document's tagged fields, which
	// SearchIndexed's eager loads fill.
	index := searchtest.New(client)
	if err := search.Sync(ctx, a); err != nil {
		t.Fatal(err)
	}
	documents := index.Documents[article]()
	want := map[string]any{"id": a.ID, "title": "Carbonara at home", "author": "Taylor", "user_id": taylor.ID}
	if len(documents) != 1 || !reflect.DeepEqual(documents[0], want) {
		t.Errorf("the index holds %v, want %v", documents, want)
	}
	found, err = search.Query[article]("taylor").WhereEq("author", "Taylor").Get(ctx)
	if err != nil || len(found) != 1 || found[0].ID != a.ID {
		t.Errorf("found %v and %v, want the article by its author", found, err)
	}

}

func TestNewRejectsSearchTagsBesideADocumentStruct(t *testing.T) {
	_, err := laravel.New(laravel.Options{Config: laraveltest.Config(), Searchable: []any{taggedArticle{}}})
	if want := "search: search_test.taggedArticle has a SearchDocument method, so the index holds search_test.articleDocument's tagged fields, and search_test.taggedArticle.Title's search tag does nothing: move it to search_test.articleDocument"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New returned %v, want an error containing %q", err, want)
	}
}

type taggedArticle struct {
	ID    int64
	Title string `search:"text"`
}

func (taggedArticle) SearchDocument(context.Context) (articleDocument, error) {
	return articleDocument{}, nil
}
