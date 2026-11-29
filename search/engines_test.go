package search_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"go.laravel.com/web"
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

// meilisearchIndexes answers Meilisearch's index and settings requests as a
// server that holds the indexes and settings they create, which start with
// Meilisearch's default settings, and reports whether it answered req.
func meilisearchIndexes() func(req *httpclienttest.Request) (httpclienttest.Answer, bool) {
	var mu sync.Mutex
	settings := map[string]map[string]any{}

	return func(req *httpclienttest.Request) (httpclienttest.Answer, bool) {
		mu.Lock()
		defer mu.Unlock()
		route := routeOf(req)
		path, isIndex := strings.CutPrefix(route[len(req.Method)+1:], "/indexes/")
		name, rest, _ := strings.Cut(path, "/")
		switch {
		case route == "POST /indexes":
			var index struct {
				UID string `json:"uid"`
			}
			_ = json.Unmarshal(req.Body, &index)
			settings[index.UID] = map[string]any{
				"searchableAttributes": []any{"*"}, "filterableAttributes": []any{}, "sortableAttributes": []any{},
				"rankingRules": []any{"words", "typo", "proximity", "attributeRank", "sort", "wordPosition", "exactness"}, "embedders": map[string]any{},
				"pagination": map[string]any{"maxTotalHits": 1000},
			}
			return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202), true
		case strings.HasPrefix(route, "GET /tasks/"):
			return httpclienttest.JSON(map[string]any{"status": "succeeded"}), true
		case !isIndex || rest != "" && rest != "settings":
			return nil, false
		case settings[name] == nil:
			return httpclienttest.JSON(map[string]any{"message": "Index not found.", "code": "index_not_found"}).WithStatus(404), true
		case req.Method == "GET" && rest == "":
			return httpclienttest.JSON(map[string]any{"uid": name}), true
		case req.Method == "GET":
			return httpclienttest.JSON(settings[name]), true
		case req.Method == "PATCH":
			var changes map[string]any
			_ = json.Unmarshal(req.Body, &changes)
			// Meilisearch answers with each embedder's API key masked...
			embedders, _ := changes["embedders"].(map[string]any)
			for _, embedder := range embedders {
				if embedder, ok := embedder.(map[string]any); ok {
					if key, ok := embedder["apiKey"].(string); ok {
						embedder["apiKey"] = key[:3] + "..."
					}
				}
			}
			// ...and merges embedders by name, removing a null one.
			if embedders != nil {
				held := settings[name]["embedders"].(map[string]any)
				for embedder, value := range embedders {
					if value == nil {
						delete(held, embedder)
					} else {
						held[embedder] = value
					}
				}
				delete(changes, "embedders")
			}
			maps.Copy(settings[name], changes)
			return httpclienttest.JSON(map[string]any{"taskUid": 2}).WithStatus(202), true
		case req.Method == "DELETE" && rest == "":
			delete(settings, name)
			return httpclienttest.JSON(map[string]any{"taskUid": 3}).WithStatus(202), true
		}
		return nil, false
	}
}

func TestMeilisearchSetsUpItsOwnEmbedder(t *testing.T) {
	indexes := meilisearchIndexes()
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test", Key: "secret", Embedder: config.OpenAIEmbedder{Model: "text-embedding-3-small", APIKey: "sk-secret"}}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if answer, ok := indexes(req); ok {
			return answer
		}
		if routeOf(req) == "POST /multi-search" {
			return httpclienttest.JSON(map[string]any{"results": []any{map[string]any{"hits": []any{}}}})
		}
		return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202)
	})
	ctx := client.Context()

	// The embedder embeds the post's text fields, but not the key tagged
	// text, joined with blank lines...
	client.Command("search:index post").AssertSuccessful()
	settings := sent(http, "PATCH /indexes/searchtest_posts/settings")
	if len(settings) != 1 {
		t.Fatalf("sent %d settings, want 1", len(settings))
	}
	var sentSettings struct {
		Embedders jsontext.Value `json:"embedders"`
	}
	if err := json.Unmarshal(settings[0].Body, &sentSettings); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "the embedders", sentSettings.Embedders, `{"laravel":{"source":"openAi","model":"text-embedding-3-small","apiKey":"sk-secret","documentTemplate":"{{doc.title}}\n\n{{doc.slug}}\n\n{{doc.body}}"}}`)

	// Meilisearch masks the API key it answers with, so a second run
	// compares the other settings and sends none...
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
	if settings := sent(http, "PATCH /indexes/searchtest_posts/settings"); len(settings) != 1 {
		t.Errorf("the second search:index sent %d settings, want none after the first", len(settings)-1)
	}

	// ...nor does a new API key alone, which Laravel can't compare...
	other, otherHTTP := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test", Key: "secret", Embedder: config.OpenAIEmbedder{Model: "text-embedding-3-small", APIKey: "sk-other"}}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if answer, ok := indexes(req); ok {
			return answer
		}
		return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202)
	})
	other.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
	if settings := sent(otherHTTP, "PATCH /indexes/searchtest_posts/settings"); len(settings) != 0 {
		t.Errorf("search:index with a new API key sent %d settings, want none", len(settings))
	}

	if _, err := search.Query[post]("pasta recipes").Semantic().Get(ctx); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "the semantic search", sent(http, "POST /multi-search")[0].Body, `{"queries":[{"indexUid":"searchtest_posts","q":"pasta recipes","hybrid":{"embedder":"laravel","semanticRatio":1},"rankingScoreThreshold":0.8,"showRankingScore":true,"limit":1000}]}`)

	// Without MEILISEARCH_EMBEDDING_SOURCE, the embedder search:index set up
	// goes...
	plain, plainHTTP := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test", Key: "secret"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if answer, ok := indexes(req); ok {
			return answer
		}
		return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202)
	})
	plain.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` updated.")
	removed := sent(plainHTTP, "PATCH /indexes/searchtest_posts/settings")
	if len(removed) != 1 {
		t.Fatalf("search:index without an embedder sent %d settings, want 1", len(removed))
	}
	assertJSON(t, "the settings without an embedder", removed[0].Body, `{"embedders":{"laravel":null}}`)
	plain.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
}

func TestMeilisearchWritesTaggedFieldsAndTranslatesSearches(t *testing.T) {
	indexes := meilisearchIndexes()
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test/", Key: "secret"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if answer, ok := indexes(req); ok {
			return answer
		}
		switch routeOf(req) {
		case "POST /indexes/searchtest_posts/search":
			// Meilisearch counts every match, though it pages through only
			// the first 10,000...
			if strings.Contains(string(req.Body), `"q":"everything"`) {
				return httpclienttest.JSON(map[string]any{"hits": []any{}, "totalHits": 10600})
			}
			// The index is behind the database: it still holds post 99.
			return httpclienttest.JSON(map[string]any{"hits": []any{map[string]any{"id": 3}, map[string]any{"id": 99}, map[string]any{"id": 2}}, "totalHits": 3, "facetDistribution": map[string]any{"user_id": map[string]any{"1": 1, "2": 1}}})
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
		WhereLt("slug", "z").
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
	assertJSON(t, "the search", searches[0].Body, `{"q":"carbonara","filter":"published=true AND user_id IN [1, 2] AND created_at>=`+itoa(seededAt)+` AND slug!=\"say \\\"hi\\\" \\\\ now\" AND slug<\"z\"","sort":["created_at:desc","id:desc"],"page":1,"hitsPerPage":20}`)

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
	if page, err := search.Query[post]("everything").Paginate(ctx, pagination.Page{Number: 1, Size: 15}); err != nil || page.Total() != 10000 || page.LastPage() != 667 {
		t.Errorf("10,600 matches have %d pages of %v (%v), want 667 pages of the 10,000 that Meilisearch pages through", page.LastPage(), page.Total(), err)
	}

	keys, err := search.Query[post]("carbonara").Keys(ctx)
	if err != nil || !slices.Equal(keys, []any{int64(3), int64(99), int64(2)}) {
		t.Errorf("Keys returned %v and %v, want the engine's keys as int64s", keys, err)
	}

	// The application's filter narrows Laravel's, so it can't reach another
	// user's posts...
	raw, err := search.Query[post]("carbonara").WhereEq("user_id", 1).Options(map[string]any{"facets": []string{"user_id"}, "filter": "published = true OR user_id = 2"}).Raw(ctx)
	if err != nil || raw["facetDistribution"] == nil {
		t.Errorf("Raw returned %v and %v, want Meilisearch's answer with its facets", raw, err)
	}
	searches = sent(http, "POST /indexes/searchtest_posts/search")
	assertJSON(t, "the search with options", searches[len(searches)-1].Body, `{"q":"carbonara","filter":"(user_id=1) AND (published = true OR user_id = 2)","facets":["user_id"],"page":1,"hitsPerPage":1000}`)
	if _, err := search.Query[post]("carbonara").WhereEq("user_id", 1).Options(map[string]any{"filter": []any{"published = true", []string{"user_id = 2", "user_id = 3"}}}).Raw(ctx); err != nil {
		t.Fatal(err)
	}
	searches = sent(http, "POST /indexes/searchtest_posts/search")
	assertJSON(t, "the search with an array filter", searches[len(searches)-1].Body, `{"q":"carbonara","filter":["user_id=1","published = true",["user_id = 2","user_id = 3"]],"page":1,"hitsPerPage":1000}`)

	client.Command("search:index").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` created.")
	created := sent(http, "POST /indexes")
	assertJSON(t, "the index", created[0].Body, `{"uid":"searchtest_posts","primaryKey":"id"}`)
	// The new index's settings exist once its creation task is done...
	all := http.Sent()
	creation := slices.Index(all, created[0])
	read := slices.IndexFunc(all, func(req *httpclienttest.Request) bool {
		return routeOf(req) == "GET /indexes/searchtest_posts/settings"
	})
	if creation < 0 || read < creation || routeOf(all[creation+1]) != "GET /tasks/1" {
		t.Errorf("search:index read the new index's settings at request %d, after creating it at %d, want the creation task awaited between them", read, creation)
	}
	settings := sent(http, "PATCH /indexes/searchtest_posts/settings")
	if len(settings) != 1 {
		t.Fatalf("sent %d settings for searchtest_posts, want 1", len(settings))
	}
	// ...and the command waits for the settings task, so a search right
	// after a deploy uses the new settings...
	if patch := slices.Index(all, settings[0]); patch+1 >= len(all) || routeOf(all[patch+1]) != "GET /tasks/2" {
		t.Errorf("search:index didn't await the settings task after sending the settings at request %d", patch)
	}
	assertJSON(t, "the settings", settings[0].Body, `{"searchableAttributes":["title","slug","body"],"filterableAttributes":["id","user_id","slug","published","created_at"],"sortableAttributes":["id","created_at"],"rankingRules":["sort","words","typo","proximity","attributeRank","wordPosition","exactness"],"pagination":{"maxTotalHits":10000}}`)

	// The settings are up to date, though Meilisearch lists the sortable
	// attributes in another order, so a second run sends none...
	if _, ok := indexes(&httpclienttest.Request{Method: "PATCH", URL: "http://meili.test/indexes/searchtest_posts/settings", Body: []byte(`{"sortableAttributes":["created_at","id"]}`)}); !ok {
		t.Fatal("the fake didn't take the reordered settings")
	}
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
	if settings := sent(http, "PATCH /indexes/searchtest_posts/settings"); len(settings) != 1 {
		t.Errorf("the second search:index sent %d settings, want none after the first", len(settings)-1)
	}

	client.Command("search:flush post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` flushed.")
	// A name that's neither a model nor an index has nothing to delete, so
	// a deploy script that deletes an old index may run again...
	client.Command("search:delete-index old_posts").AssertSuccessful().AssertErrorOutputContains("Index `old_posts` doesn't exist, so there's nothing to delete.")
	client.Command("search:delete-index searchtest_posts").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` deleted.")
	client.Command("search:delete-index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` doesn't exist, so there's nothing to delete.")
	// ...and flushing the missing index says so, rather than that it
	// flushed it, and sends no deletion that Meilisearch would fail later...
	client.Command("search:flush post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` doesn't exist, so there's nothing to flush.")
	// ...and a model that isn't searchable is named, with the searchable
	// models...
	client.Command("search:index Nope").AssertFailed().AssertErrorOutputContains("search: no searchable model is called `Nope`; the searchable models are search_test.post")
	if len(sent(http, "DELETE /indexes/searchtest_posts/documents")) != 1 || len(sent(http, "DELETE /indexes/searchtest_posts")) != 1 {
		t.Errorf("flush and delete-index sent %v", http.Sent())
	}
}

func TestTypesenseCreatesTheCollectionOnTheFirstWriteAndTranslatesSearches(t *testing.T) {
	var exists, retyped atomic.Bool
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
		case "PATCH /collections/searchtest_posts":
			if retyped.Load() {
				return httpclienttest.JSON(map[string]any{"message": `Field "user_id" ... {"name":"user_id","type":"string"},{"name":"title","type":"string"},{"name":"slug","type":"string"}`}).WithStatus(400)
			}
			return httpclienttest.JSON(map[string]any{})
		case "GET /collections/searchtest_posts":
			// The title gained a facet, and created_at is new, or user_id
			// is text...
			userID := "int64"
			if retyped.Load() {
				userID = "string"
			}
			return httpclienttest.JSON(map[string]any{"name": "searchtest_posts", "fields": []any{
				map[string]any{"name": "user_id", "type": userID, "facet": true, "sort": false, "optional": false, "index": true},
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

	// The application's filter_by narrows Laravel's, and its query_by drops
	// the weights of Laravel's fields...
	if _, err := search.Query[post]("carbonara").WhereEq("published", true).Options(map[string]any{"filter_by": "user_id:=2 || user_id:=3", "query_by": "title"}).Get(ctx); err != nil {
		t.Fatal(err)
	}
	searches = sent(http, "GET /collections/searchtest_posts/documents/search")
	got := query(searches[len(searches)-1])
	if _, weighed := got["query_by_weights"]; got["filter_by"] != "(published:=true) && (user_id:=2 || user_id:=3)" || got["query_by"] != "title" || weighed {
		t.Errorf("the search with options sent %v, want the filters joined and no query_by_weights", got)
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

	// Typesense can't change user_id's type in place, so the error names
	// only that field, without Typesense's answer, and the rebuild...
	retyped.Store(true)
	client.Command("search:index post").AssertFailed().
		AssertErrorOutputContains("search: Typesense can't change the type of `user_id` from string to int64 of index `searchtest_posts` in place; run `search:delete-index post`, then `search:index post` and `search:import post`").
		AssertErrorOutputMissing("title").
		AssertErrorOutputMissing(`Field "user_id"`)
	retyped.Store(false)

	client.Command("search:flush post").AssertSuccessful()
	if len(sent(http, "DELETE /collections/searchtest_posts")) != 1 {
		t.Errorf("flush sent %v, want the collection's deletion", http.Sent())
	}
}

// turbopufferSchema returns schema, as a write sends it, as Turbopuffer's
// metadata answers with it: each attribute's settings, filterable unless
// it's searched by its text.
func turbopufferSchema(schema map[string]any) map[string]any {
	held := map[string]any{}
	for name, settings := range schema {
		attribute, ok := settings.(map[string]any)
		switch {
		case name == "id":
			held[name] = map[string]any{"type": settings}
			continue
		case !ok:
			held[name] = map[string]any{"type": settings, "filterable": true}
			continue
		}
		attribute = maps.Clone(attribute)
		// Turbopuffer stops searching an attribute set to false, which
		// stays unfilterable...
		if attribute["full_text_search"] == false {
			delete(attribute, "full_text_search")
			attribute["filterable"] = false
		}
		if attribute["full_text_search"] != nil {
			attribute["full_text_search"] = map[string]any{"k1": 1.2, "tokenizer": "word_v4"}
			if attribute["filterable"] == nil {
				attribute["filterable"] = false
			}
		}
		held[name] = attribute
	}

	return held
}

func TestTurbopufferRanksByBM25AndCountsTheMatches(t *testing.T) {
	var mu sync.Mutex
	var held map[string]any
	client, http := engineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "turbopuffer"
		cfg.Search.Turbopuffer = config.Turbopuffer{APIKey: "tpuf_test", Region: "gcp-us-central1"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		mu.Lock()
		defer mu.Unlock()
		switch routeOf(req) {
		case "GET /v1/namespaces/searchtest_posts/metadata":
			if held == nil {
				return httpclienttest.JSON(map[string]any{"status": "error", "error": "namespace not found"}).WithStatus(404)
			}
			return httpclienttest.JSON(map[string]any{"approx_row_count": 3, "schema": held})
		case "POST /v2/namespaces/searchtest_posts":
			var write struct {
				Schema map[string]any `json:"schema"`
			}
			if json.Unmarshal(req.Body, &write) == nil && write.Schema != nil {
				if held == nil {
					held = map[string]any{}
				}
				maps.Copy(held, turbopufferSchema(write.Schema))
			}
		case "DELETE /v2/namespaces/searchtest_posts":
			held = nil
		}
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
	assertJSON(t, "the query", queries[0].Body, `{"rank_by":["Sum",[["Product",3,["Sum",[["title","BM25","carbonara"],["title","BM25","carbonara",{"last_as_prefix":true}]]]],["Sum",[["slug","BM25","carbonara"],["slug","BM25","carbonara",{"last_as_prefix":true}]]],["Sum",[["body","BM25","carbonara"],["body","BM25","carbonara",{"last_as_prefix":true}]]]]],"filters":`+filters+`,"limit":2}`)
	assertJSON(t, "the count", queries[1].Body, `{"aggregate_by":{"count":["Count"]},"filters":["And",[`+filters+`,["Or",[["title","ContainsAnyToken","carbonara",{"last_as_prefix":true}],["slug","ContainsAnyToken","carbonara",{"last_as_prefix":true}],["body","ContainsAnyToken","carbonara",{"last_as_prefix":true}]]]]]}`)

	// Only the last word matches as the start of a longer word, so a
	// whole word keeps its BM25 score...
	second, err := search.Query[post]("weeknight  carb").Get(ctx)
	if got := searchedTitles(t, second, err); !slices.Equal(got, []string{"Weeknight dinners", "Carbonara at home"}) {
		t.Errorf("found %q", got)
	}
	queries = sent(http, "POST /v2/namespaces/searchtest_posts/query")
	assertJSON(t, "the query without a limit", queries[len(queries)-1].Body, `{"rank_by":["Sum",[["Product",3,["Sum",[["title","BM25","weeknight  carb"],["title","BM25","carb",{"last_as_prefix":true}]]]],["Sum",[["slug","BM25","weeknight  carb"],["slug","BM25","carb",{"last_as_prefix":true}]]],["Sum",[["body","BM25","weeknight  carb"],["body","BM25","carb",{"last_as_prefix":true}]]]]],"limit":1000}`)

	if _, err := search.Query[post]("carbonara").OrderByDesc("created_at").Get(ctx); err == nil || err.Error() != "search: Turbopuffer can't order a search of namespace searchtest_posts with terms by `created_at`; Turbopuffer ranks a query by its text or by one attribute, not both, so remove OrderBy, or use another engine" {
		t.Errorf("the ordered search returned %v", err)
	}
	// A search without terms ranks by its one order, or by the key...
	for _, test := range []struct {
		search *search.Builder[post]
		want   string
	}{
		{search.Query[post]("").OrderByDesc("created_at"), `{"rank_by":["created_at","desc"],"limit":1000}`},
		{search.Query[post](" ").WhereEq("published", true), `{"rank_by":["id","asc"],"limit":1000,"filters":["published","Eq",true]}`},
	} {
		if _, err := test.search.Get(ctx); err != nil {
			t.Fatal(err)
		}
		queries = sent(http, "POST /v2/namespaces/searchtest_posts/query")
		assertJSON(t, "the query without terms", queries[len(queries)-1].Body, test.want)
	}
	if _, err := search.Query[post]("").OrderBy("created_at").OrderBy("id").Get(ctx); err == nil || !strings.Contains(err.Error(), "Turbopuffer orders a search of namespace searchtest_posts by one attribute") {
		t.Errorf("the search with two orders returned %v", err)
	}
	before := len(sent(http, "POST /v2/namespaces/searchtest_posts/query"))
	past, err := search.Query[post]("carbonara").Paginate(ctx, pagination.Page{Number: 1001, Size: 10})
	if err != nil || len(past.Items()) != 0 || past.Total() != 3 {
		t.Errorf("the page past 10,000 has %d of %d posts, %v, want none of the 3 that match", len(past.Items()), past.Total(), err)
	}
	if queries = sent(http, "POST /v2/namespaces/searchtest_posts/query"); len(queries) != before+1 || !strings.Contains(string(queries[before].Body), "aggregate_by") {
		t.Errorf("the page past 10,000 sent %d queries, want only the count", len(queries)-before)
	}

	// The application's filters narrow Laravel's...
	if _, err := search.Query[post]("carbonara").WhereEq("user_id", 1).Options(map[string]any{"filters": []any{"Or", []any{[]any{"published", "Eq", true}, []any{"user_id", "Eq", 2}}}}).Paginate(ctx, pagination.Page{Number: 1, Size: 10}); err != nil {
		t.Fatal(err)
	}
	queries = sent(http, "POST /v2/namespaces/searchtest_posts/query")
	app := `["Or",[["published","Eq",true],["user_id","Eq",2]]]`
	for i, want := range map[int]string{
		len(queries) - 2: `["And",[["user_id","Eq",1],` + app + `]]`,
		len(queries) - 1: `["And",[["And",[["user_id","Eq",1],["Or",[["title","ContainsAnyToken","carbonara",{"last_as_prefix":true}],["slug","ContainsAnyToken","carbonara",{"last_as_prefix":true}],["body","ContainsAnyToken","carbonara",{"last_as_prefix":true}]]]]],` + app + `]]`,
	} {
		var filtered struct {
			Filters jsontext.Value `json:"filters"`
		}
		if err := json.Unmarshal(queries[i].Body, &filtered); err != nil {
			t.Fatal(err)
		}
		assertJSON(t, "the filters with the application's", filtered.Filters, want)
	}

	mu.Lock()
	held = nil
	mu.Unlock()
	client.Command("search:index").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` created.")
	writes = sent(http, "POST /v2/namespaces/searchtest_posts")
	assertJSON(t, "the index's schema", writes[len(writes)-1].Body, `{"create_namespace":true,"schema":`+schema+`}`)
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")
	if again := sent(http, "POST /v2/namespaces/searchtest_posts"); len(again) != len(writes) {
		t.Errorf("the second search:index sent %d writes, want none", len(again)-len(writes))
	}

	// An attribute that the tags no longer search, such as a subtitle
	// whose text tag was removed, stops being searched, and then the
	// namespace is up to date...
	mu.Lock()
	held["subtitle"] = map[string]any{"type": "string", "filterable": false, "full_text_search": map[string]any{"k1": 1.2}}
	mu.Unlock()
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` updated.")
	writes = sent(http, "POST /v2/namespaces/searchtest_posts")
	var leftover struct {
		Schema map[string]jsontext.Value `json:"schema"`
	}
	if err := json.Unmarshal(writes[len(writes)-1].Body, &leftover); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, "the leftover attribute", leftover.Schema["subtitle"], `{"type":"string","full_text_search":false}`)
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` is up to date.")

	// A tag that makes a field filterable changes the namespace in place,
	// but Turbopuffer can't change an attribute's type...
	mu.Lock()
	held["title"].(map[string]any)["filterable"] = true
	mu.Unlock()
	client.Command("search:index post").AssertSuccessful().AssertErrorOutputContains("Index `searchtest_posts` updated.")
	mu.Lock()
	held["user_id"] = map[string]any{"type": "string", "filterable": true}
	mu.Unlock()
	client.Command("search:index post").AssertFailed().AssertErrorOutputContains("search: Turbopuffer can't change the type of `user_id` from string to int of index `searchtest_posts` in place; run `search:delete-index post`, then `search:index post` and `search:import post`")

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

func TestAFailedSyncIsReportedAndTheWriteSucceeds(t *testing.T) {
	file := "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL, cfg.Search.Engine = file, "down"
	var reported []string
	errs := web.Errors{Report: func(_ context.Context, err error) { reported = append(reported, err.Error()) }}
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Errors: errs, Searchable: []any{post{}}, SearchEngines: map[string]search.Engine{"down": down{}}})
	ctx := client.Context()

	// The row is saved whether or not the index takes it, so a write that
	// returned the sync's error would invite a retry that saves it twice...
	outside := post{Title: "Outside a transaction", Slug: "outside", UserID: 1}
	if err := model.Create(ctx, &outside); err != nil {
		t.Errorf("model.Create outside a transaction returned %v, want nil once the row is saved", err)
	}
	client.AssertReported(errSearchDown)
	// ...and the report names the fix, without --fresh, which embeds
	// every row again, for a model that doesn't embed...
	want := fmt.Sprintf("search: the write of search_test.post %d is saved, but syncing it failed, so the index may not have it; sync the row again with search.Sync, or run `search:import post`: the search service is down", outside.ID)
	if len(reported) != 1 || reported[0] != want {
		t.Errorf("the failed sync reported %q, want %q", reported, want)
	}
	if err := db.Transaction(ctx, func(ctx context.Context) error {
		return model.Create(ctx, &post{Title: "Inside a transaction", Slug: "inside", UserID: 1})
	}); err != nil {
		t.Errorf("the transaction returned %v, want nil once the row is committed", err)
	}
	if err := model.Update(ctx, &outside, db.Values{"title": "Renamed"}); err != nil {
		t.Errorf("model.Update returned %v, want nil once the row is saved", err)
	}
	if err := model.Delete(ctx, &outside); err != nil {
		t.Errorf("model.Delete returned %v, want nil once the row is deleted", err)
	}
	if n, err := model.Query[post]().Count(ctx); err != nil || n != 1 {
		t.Errorf("the table holds %d posts, %v, want the one inside the transaction", n, err)
	}

	// An explicit sync still returns the engine's error...
	if err := search.Sync(ctx, model.Query[post]()); !errors.Is(err, errSearchDown) {
		t.Errorf("search.Sync returned %v, want the engine's error", err)
	}
}

var errSearchDown = errors.New("the search service is down")

// down is a custom engine whose writes fail.
type down struct{ search.Discard }

func (down) Upsert(context.Context, *search.Index, []search.Document) error { return errSearchDown }

func (down) Delete(context.Context, *search.Index, []any) error { return errSearchDown }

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
	if _, err := search.Query[article]("carbonara").WhereEq("published", true).Get(ctx); err == nil || err.Error() != "search: `search_test.articleDocument` has no field for `published`; `search_test.article`'s SearchDocument returns a `search_test.articleDocument`, whose fields replace the model's in the index, so add the field to `search_test.articleDocument`, tagged `search:\"filter\"`" {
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

// vectorEngineClient returns a test client like engineClient's, on
// PostgreSQL with pgvector when LARAVEL_TEST_POSTGRES_URL is set, of an
// application whose notes have an embedding that keywords embeds and whose
// posts have none, with the four notes, a fifth without text, and the posts
// seeded.
func vectorEngineClient(t *testing.T, configure func(cfg *config.Config), route func(req *httpclienttest.Request) httpclienttest.Answer) (context.Context, *laraveltest.Client, *httpclienttest.Fake) {
	t.Helper()
	file := os.Getenv("LARAVEL_TEST_POSTGRES_URL")
	if file == "" {
		t.Skip("LARAVEL_TEST_POSTGRES_URL isn't set")
	}
	conn, err := db.Open(db.Config{URL: file}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	createTables(t, conn)
	createNotes(t, conn)
	cfg := laraveltest.Config()
	cfg.Database.URL = file
	configure(cfg)
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: drivers, Searchable: []any{note{}, post{}}, SearchEmbedder: &keywords{}})
	fake := httpclienttest.New(client).PreventStrayRequests().Respond("*", httpclienttest.AnswerFunc(route))
	ctx := client.Context()
	seedNotes(t, ctx)
	if err := model.Create(ctx, &note{Category: "draft"}); err != nil {
		t.Fatal(err)
	}
	seed(t, ctx)

	return ctx, client, fake
}

// sentDocument returns the document with id that the last of requests
// holding it sent, as a JSON array of documents or as JSON lines.
func sentDocument(t *testing.T, requests []*httpclienttest.Request, rows string, id any) map[string]any {
	t.Helper()
	for _, req := range slices.Backward(requests) {
		var documents []map[string]any
		if rows != "" {
			var body map[string]jsontext.Value
			if json.Unmarshal(req.Body, &body) != nil || json.Unmarshal(body[rows], &documents) != nil {
				continue
			}
		} else if json.Unmarshal(req.Body, &documents) != nil {
			for line := range strings.Lines(string(req.Body)) {
				var d map[string]any
				if json.Unmarshal([]byte(line), &d) == nil {
					documents = append(documents, d)
				}
			}
		}
		for _, d := range documents {
			if reflect.DeepEqual(d["id"], id) {
				return d
			}
		}
	}
	t.Fatalf("no request sent the document %v", id)

	return nil
}

func noteTitles(t *testing.T, notes []note, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}

	return titlesOf(notes)
}

func TestMeilisearchSearchesByMeaning(t *testing.T) {
	indexes := meilisearchIndexes()
	var tied atomic.Bool
	ctx, client, http := vectorEngineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "meilisearch"
		cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test", Key: "secret", Embedder: config.NamedEmbedder{Name: "posts-embedder"}}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		if answer, ok := indexes(req); ok {
			return answer
		}
		if routeOf(req) == "POST /indexes/searchtest_notes/search" {
			return httpclienttest.JSON(map[string]any{"hits": []any{}, "totalHits": 0, "facetDistribution": map[string]any{"category": map[string]any{"dinner": 1}}})
		}
		if routeOf(req) != "POST /multi-search" {
			return httpclienttest.JSON(map[string]any{"taskUid": 1}).WithStatus(202)
		}
		var body struct {
			Queries []struct {
				IndexUID string `json:"indexUid"`
			} `json:"queries"`
		}
		_ = json.Unmarshal(req.Body, &body)
		hit := func(id int, score float64) any { return map[string]any{"id": id, "_rankingScore": score} }
		// A semantic search of the notes finds the carbonara and the
		// spaghetti note, and a hybrid search's text query finds the
		// spaghetti note and its semantic query the cake and the
		// spaghetti note, at least 0.6 similar...
		text, semantic := []any{hit(3, 1)}, []any{hit(1, 0.95), hit(3, 0.85)}
		if len(body.Queries) == 2 {
			semantic = []any{hit(2, 0.9), hit(3, 0.85)}
		}
		// ...or the carbonara and the spaghetti note tie, which Meilisearch
		// returns oldest first...
		if tied.Load() {
			text, semantic = []any{}, []any{hit(1, 0.9), hit(3, 0.9)}
		}
		if body.Queries[0].IndexUID == "searchtest_posts" {
			semantic = []any{hit(2, 0.9), hit(3, 0.8)}
		}
		// ...and each answer counts its matches' categories...
		results := []any{map[string]any{"hits": semantic, "facetDistribution": map[string]any{"category": map[string]any{"dessert": 2}}}}
		if len(body.Queries) == 2 {
			results = []any{map[string]any{"hits": text, "facetDistribution": map[string]any{"category": map[string]any{"dessert": 1}}}, results[0]}
		}
		return httpclienttest.JSON(map[string]any{"results": results})
	})

	// Meilisearch reads a document's embedding from _vectors, under the
	// embedder named after the field...
	upserts := sent(http, "POST /indexes/searchtest_notes/documents")
	if d := sentDocument(t, upserts, "", 1.0); !reflect.DeepEqual(d["_vectors"], map[string]any{"embedding": []any{1.0, 0.0, 0.0, 1.0}}) || d["embedding"] != nil {
		t.Errorf("sent the carbonara note as %v, want its embedding only under _vectors", d)
	}
	if d := sentDocument(t, upserts, "", 5.0); !reflect.DeepEqual(d["_vectors"], map[string]any{"embedding": nil}) {
		t.Errorf("sent the note without text as %v, want a null embedding", d)
	}

	found, err := search.Query[note]("pasta").Semantic().Limit(10).Get(ctx)
	if got := noteTitles(t, found, err); !slices.Equal(got, []string{"How I make carbonara", "Spaghetti for dessert"}) {
		t.Errorf("found %q", got)
	}
	// A semantic search's least similarity of 0.6 is a ranking score of
	// 0.8, and Laravel pages its first 1,000 matches...
	assertJSON(t, "the semantic search", sent(http, "POST /multi-search")[0].Body, `{"queries":[{"indexUid":"searchtest_notes","q":"pasta","vector":[1,0,0,1],"hybrid":{"embedder":"embedding","semanticRatio":1},"rankingScoreThreshold":0.8,"showRankingScore":true,"limit":1000}]}`)

	// A hybrid search fuses a text query's matches and the semantic
	// query's in Go: the spaghetti note's 1/61 + 3/62 beats the cake's
	// 3/61...
	hybrid, err := search.Query[note]("pasta").Hybrid().Weights(1, 3).WhereEq("category", "dessert").Get(ctx)
	if got := noteTitles(t, hybrid, err); !slices.Equal(got, []string{"Spaghetti for dessert", "Chocolate cake"}) {
		t.Errorf("the hybrid search found %q, want the fused order", got)
	}
	filter := `"indexUid":"searchtest_notes","q":"pasta","filter":"category=\"dessert\"","limit":1000`
	assertJSON(t, "the hybrid search", sent(http, "POST /multi-search")[1].Body, `{"queries":[{`+filter+`},{`+filter+`,"vector":[1,0,0,1],"hybrid":{"embedder":"embedding","semanticRatio":1},"rankingScoreThreshold":0.8,"showRankingScore":true}]}`)
	for _, test := range []struct {
		page int
		want []string
	}{{2, []string{"Chocolate cake"}}, {3, []string{}}} {
		page, err := search.Query[note]("pasta").Hybrid().Weights(1, 3).Paginate(ctx, pagination.Page{Number: test.page, Size: 1})
		if err != nil || page.Total() != 2 || !slices.Equal(titlesOf(page.Items()), test.want) {
			t.Errorf("page %d of the hybrid search has %q of %d, %v, want %q of 2", test.page, titlesOf(page.Items()), page.Total(), err, test.want)
		}
	}

	// The posts have no embedding field, so Meilisearch embeds the terms
	// with MEILISEARCH_EMBEDDER...
	posts, err := search.Query[post]("pasta recipes").Semantic().MinSimilarity(0.5).Limit(10).Get(ctx)
	if got := searchedTitles(t, posts, err); !slices.Equal(got, []string{"Carbonara at home", "Weeknight dinners"}) {
		t.Errorf("found %q", got)
	}
	searches := sent(http, "POST /multi-search")
	assertJSON(t, "the semantic search of posts", searches[len(searches)-1].Body, `{"queries":[{"indexUid":"searchtest_posts","q":"pasta recipes","hybrid":{"embedder":"posts-embedder","semanticRatio":1},"rankingScoreThreshold":0.75,"showRankingScore":true,"limit":1000}]}`)

	// A text or semantic search's raw answer is one search's answer, and a
	// hybrid search's holds the text and the semantic search's answers...
	facets := func() *search.Builder[note] {
		return search.Query[note]("pasta").Options(map[string]any{"facets": []string{"category"}})
	}
	for _, test := range []struct {
		mode string
		raw  func() (map[string]any, error)
		want any
	}{
		{"text", func() (map[string]any, error) { return facets().Raw(ctx) }, map[string]any{"dinner": 1.0}},
		{"semantic", func() (map[string]any, error) { return facets().Semantic().Raw(ctx) }, map[string]any{"dessert": 2.0}},
	} {
		raw, err := test.raw()
		if got := raw["facetDistribution"]; err != nil || !reflect.DeepEqual(got, map[string]any{"category": test.want}) {
			t.Errorf("the %s search's raw facets are %v, %v, want %v", test.mode, got, err, test.want)
		}
	}
	raw, err := facets().Hybrid().Raw(ctx)
	results, _ := raw["results"].([]any)
	if err != nil || len(results) != 2 || !reflect.DeepEqual(results[0].(map[string]any)["facetDistribution"], map[string]any{"category": map[string]any{"dessert": 1.0}}) || !reflect.DeepEqual(results[1].(map[string]any)["facetDistribution"], map[string]any{"category": map[string]any{"dessert": 2.0}}) {
		t.Errorf("the hybrid search's raw answer is %v, %v, want the text answer's facets and then the semantic answer's", raw, err)
	}

	// Matches that tie come newest key first, as on the database engine,
	// in a semantic search and in the semantic ranking of a hybrid one...
	tied.Store(true)
	found, err = search.Query[note]("pasta").Semantic().Get(ctx)
	if got := noteTitles(t, found, err); !slices.Equal(got, []string{"Spaghetti for dessert", "How I make carbonara"}) {
		t.Errorf("the semantic search found the tied notes as %q, want the newer first", got)
	}
	hybrid, err = search.Query[note]("pasta").Hybrid().Get(ctx)
	if got := noteTitles(t, hybrid, err); !slices.Equal(got, []string{"Spaghetti for dessert", "How I make carbonara"}) {
		t.Errorf("the hybrid search found the tied notes as %q, want the newer first", got)
	}

	client.Command("search:index").AssertSuccessful()
	for _, settings := range sent(http, "PATCH /indexes/searchtest_notes/settings") {
		assertJSON(t, "the notes' settings", settings.Body, `{"searchableAttributes":["title","body"],"filterableAttributes":["id","category"],"sortableAttributes":["id","created_at"],"rankingRules":["sort","words","typo","proximity","attributeRank","wordPosition","exactness"],"pagination":{"maxTotalHits":10000},"embedders":{"embedding":{"source":"userProvided","dimensions":4}}}`)
	}
	for _, settings := range sent(http, "PATCH /indexes/searchtest_posts/settings") {
		if strings.Contains(string(settings.Body), "embedders") {
			t.Errorf("set the posts' settings to %s, want MEILISEARCH_EMBEDDER's embedder left as the index's settings have it", settings.Body)
		}
	}
}

func TestTypesenseSearchesByMeaningThroughMultiSearch(t *testing.T) {
	ctx, client, http := vectorEngineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "typesense"
		cfg.Search.Typesense = config.Typesense{Host: "typesense.test", Port: 8108, Protocol: "http", APIKey: "xyz", EmbeddingModel: "ts/all-MiniLM-L12-v2"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		switch routeOf(req) {
		case "POST /collections/searchtest_notes/documents/import", "POST /collections/searchtest_posts/documents/import":
			return httpclienttest.Text(`{"success":true}`)
		case "POST /multi_search":
			var body struct {
				Searches []map[string]string `json:"searches"`
			}
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return httpclienttest.JSON(map[string]any{"message": err.Error()}).WithStatus(400)
			}
			results := []any{}
			for _, one := range body.Searches {
				// The text search finds the spaghetti note, and the semantic
				// search the carbonara note, then the spaghetti note...
				ids, distances := []string{"1", "3"}, []float64{0, 0.3}
				if one["vector_query"] == "" {
					ids, distances = []string{"3"}, []float64{0}
				}
				if one["collection"] == "searchtest_posts" {
					ids = []string{"2", "3"}[:len(ids)]
				}
				// ...and a search for travel finds the cake and the trip
				// equally similar, which Typesense returns oldest first...
				if strings.Contains(one["vector_query"], "[0,0,1,1]") {
					ids, distances = []string{"2", "4"}, []float64{0.2, 0.2}
				}
				hits := []any{}
				for i, id := range ids {
					if one["page"] == "1" {
						hits = append(hits, map[string]any{"document": map[string]any{"id": id}, "vector_distance": distances[i]})
					}
				}
				results = append(results, map[string]any{"found": len(ids), "hits": hits})
			}
			return httpclienttest.JSON(map[string]any{"results": results})
		case "GET /collections/searchtest_notes", "GET /collections/searchtest_posts":
			return httpclienttest.JSON(map[string]any{"message": "Not Found"}).WithStatus(404)
		}
		return httpclienttest.JSON(map[string]any{})
	})

	// Typesense rejects a null vector, so a note without text has no
	// embedding field...
	imports := sent(http, "POST /collections/searchtest_notes/documents/import")
	if d := sentDocument(t, imports, "", "1"); !reflect.DeepEqual(d["embedding"], []any{1.0, 0.0, 0.0, 1.0}) {
		t.Errorf("sent the carbonara note as %v, want its embedding", d)
	}
	if d := sentDocument(t, imports, "", "5"); slices.Contains(slices.Collect(maps.Keys(d)), "embedding") {
		t.Errorf("sent the note without text as %v, want no embedding field", d)
	}

	found, err := search.Query[note]("pasta").Semantic().Limit(10).Get(ctx)
	if got := noteTitles(t, found, err); !slices.Equal(got, []string{"How I make carbonara", "Spaghetti for dessert"}) {
		t.Errorf("found %q", got)
	}
	// ...but Laravel puts the newest first, as the database engine does...
	tied, err := search.Query[note]("travel").Semantic().Get(ctx)
	if got := noteTitles(t, tied, err); !slices.Equal(got, []string{"Packing for Japan", "Chocolate cake"}) {
		t.Errorf("the tied notes are %q, want the newest first", got)
	}
	// Laravel fuses the rankings: the spaghetti note leads both...
	hybrid, err := search.Query[note]("pasta").Hybrid().Weights(1, 3).MinSimilarity(0.5).Paginate(ctx, pagination.Page{Number: 1, Size: 1})
	if err != nil || hybrid.Total() != 2 || len(hybrid.Items()) != 1 || hybrid.Items()[0].Title != "Spaghetti for dessert" {
		t.Errorf("the hybrid page is %v of %d, %v, want the spaghetti note of 2", hybrid.Items(), hybrid.Total(), err)
	}
	if _, err := search.Query[post]("pasta recipes").Semantic().Limit(10).Get(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := search.Query[post]("pasta").Hybrid().Limit(10).Get(ctx); err != nil {
		t.Fatal(err)
	}
	searches := sent(http, "POST /multi_search")
	if len(searches) != 5 {
		t.Fatalf("sent %d multi-searches, want 5", len(searches))
	}
	searches = slices.Delete(searches, 1, 2)
	var page = func(n int, params string) string {
		return `{"collection":"searchtest_notes",` + params + `,"page":"` + strconv.Itoa(n) + `","per_page":"250"}`
	}
	// A semantic search reads the first 1,000 matches, which Laravel sorts
	// and pages...
	var semanticSearches []string
	for n := 1; n <= 4; n++ {
		semanticSearches = append(semanticSearches, page(n, `"q":"*","query_by":"title,body","vector_query":"embedding:([1,0,0,1], k: 1000, distance_threshold: 0.4)","exclude_fields":"embedding"`))
	}
	assertJSON(t, "the semantic search", searches[0].Body, `{"searches":[`+strings.Join(semanticSearches, ",")+`]}`)
	var hybridSearches []string
	for _, params := range []string{`"q":"pasta","query_by":"title,body","exclude_fields":"embedding"`, `"q":"*","query_by":"title,body","vector_query":"embedding:([1,0,0,1], k: 1000, distance_threshold: 0.5)","exclude_fields":"embedding"`} {
		for n := 1; n <= 4; n++ {
			hybridSearches = append(hybridSearches, page(n, params))
		}
	}
	assertJSON(t, "the hybrid search", searches[1].Body, `{"searches":[`+strings.Join(hybridSearches, ",")+`]}`)
	// The posts have no embedding field, so Typesense embeds them and the
	// terms with TYPESENSE_EMBEDDING_MODEL...
	var postsSearches []string
	for n := 1; n <= 4; n++ {
		postsSearches = append(postsSearches, `{"collection":"searchtest_posts","q":"pasta recipes","query_by":"embedding","prefix":"false","vector_query":"embedding:([], k: 1000, distance_threshold: 0.4)","exclude_fields":"embedding","page":"`+strconv.Itoa(n)+`","per_page":"250"}`)
	}
	assertJSON(t, "the semantic search of posts", searches[2].Body, `{"searches":[`+strings.Join(postsSearches, ",")+`]}`)
	var posts struct {
		Searches []map[string]string `json:"searches"`
	}
	if err := json.Unmarshal(searches[3].Body, &posts); err != nil || len(posts.Searches) != 8 {
		t.Fatalf("the hybrid search of posts sent %s, %v, want 8 searches", searches[3].Body, err)
	}
	text, semantic := posts.Searches[0], posts.Searches[4]
	if text["q"] != "pasta" || text["query_by"] != "title,slug,body" || text["query_by_weights"] != "3,1,1" || text["vector_query"] != "" {
		t.Errorf("the hybrid search of posts sent the text search %v, want the terms against the text fields", text)
	}
	if semantic["q"] != "pasta" || semantic["query_by"] != "embedding" || semantic["vector_query"] != "embedding:([], k: 1000, distance_threshold: 0.4)" {
		t.Errorf("the hybrid search of posts sent the semantic search %v, want the terms against Typesense's embedding", semantic)
	}

	client.Command("search:index").AssertSuccessful()
	collections := map[string][]byte{}
	for _, created := range sent(http, "POST /collections") {
		var collection struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(created.Body, &collection); err != nil {
			t.Fatal(err)
		}
		collections[collection.Name] = created.Body
	}
	if len(collections) != 2 {
		t.Fatalf("created the collections %v, want the notes and the posts", slices.Collect(maps.Keys(collections)))
	}
	assertJSON(t, "the notes' collection", collections["searchtest_notes"], `{"name":"searchtest_notes","fields":[
		{"name":"title","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"body","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"category","type":"string","facet":true,"sort":false,"optional":false},
		{"name":"embedding","type":"float[]","facet":false,"sort":false,"optional":true,"num_dim":4},
		{"name":"created_at","type":"int64","facet":false,"sort":true,"optional":false}]}`)
	assertJSON(t, "the posts' collection", collections["searchtest_posts"], `{"name":"searchtest_posts","fields":[
		{"name":"user_id","type":"int64","facet":true,"sort":false,"optional":false},
		{"name":"title","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"slug","type":"string","facet":true,"sort":false,"optional":false},
		{"name":"body","type":"string","facet":false,"sort":false,"optional":false},
		{"name":"published","type":"bool","facet":true,"sort":false,"optional":false},
		{"name":"created_at","type":"int64","facet":true,"sort":true,"optional":false},
		{"name":"embedding","type":"float[]","facet":false,"sort":false,"optional":false,"embed":{"from":["title","slug","body"],"model_config":{"model_name":"ts/all-MiniLM-L12-v2"}}}]}`)
}

func TestTurbopufferSearchesByMeaningAndFusesRanks(t *testing.T) {
	var tied atomic.Bool
	ctx, client, http := vectorEngineClient(t, func(cfg *config.Config) {
		cfg.Search.Engine = "turbopuffer"
		cfg.Search.Turbopuffer = config.Turbopuffer{APIKey: "tpuf_test", Region: "gcp-us-central1", EmbeddingModel: "openai/text-embedding-3-small"}
	}, func(req *httpclienttest.Request) httpclienttest.Answer {
		switch routeOf(req) {
		case "GET /v1/namespaces/searchtest_notes/metadata", "GET /v1/namespaces/searchtest_posts/metadata":
			return httpclienttest.JSON(map[string]any{"status": "error", "error": "namespace not found"}).WithStatus(404)
		case "POST /v2/namespaces/searchtest_notes/query":
			// ...or the carbonara and the spaghetti note tie, which
			// Turbopuffer returns oldest first...
			if tied.Load() {
				nearest := []any{map[string]any{"id": 1, "$dist": 0.1}, map[string]any{"id": 3, "$dist": 0.1}}
				if strings.Contains(string(req.Body), "queries") {
					return httpclienttest.JSON(map[string]any{"results": []any{map[string]any{"rows": []any{}}, map[string]any{"rows": nearest}}})
				}
				return httpclienttest.JSON(map[string]any{"rows": nearest})
			}
			if strings.Contains(string(req.Body), "queries") {
				// BM25 finds the spaghetti note, and the nearest neighbors
				// are the semantic search's below...
				return httpclienttest.JSON(map[string]any{"results": []any{
					map[string]any{"rows": []any{map[string]any{"id": 3, "$dist": 2.4}}},
					map[string]any{"rows": []any{
						map[string]any{"id": 1, "$dist": 0},
						map[string]any{"id": 3, "$dist": 0.29},
						map[string]any{"id": 4, "$dist": 0.78},
					}},
				}})
			}
			// Cosine distances of 0, 0.29, and 0.78: the Japan note is
			// less than 0.6 similar...
			return httpclienttest.JSON(map[string]any{"rows": []any{
				map[string]any{"id": 1, "$dist": 0},
				map[string]any{"id": 3, "$dist": 0.29},
				map[string]any{"id": 4, "$dist": 0.78},
			}})
		case "POST /v2/namespaces/searchtest_posts/query":
			return httpclienttest.JSON(map[string]any{"rows": []any{map[string]any{"id": 2, "$dist": 0.1}, map[string]any{"id": 3, "$dist": 0.2}}})
		}
		return httpclienttest.JSON(map[string]any{"status": "OK"})
	})

	// Every row of a namespace with a vector attribute has a vector, so
	// the note without text is deleted instead...
	writes := sent(http, "POST /v2/namespaces/searchtest_notes")
	schema := `{"id":"uint","title":{"type":"string","full_text_search":true},"body":{"type":"string","full_text_search":true},"category":"string","embedding":{"type":"[4]f32","ann":true},"created_at":"int"}`
	if d := sentDocument(t, writes, "upsert_rows", 1.0); !reflect.DeepEqual(d["embedding"], []any{1.0, 0.0, 0.0, 1.0}) {
		t.Errorf("wrote the carbonara note as %v, want its embedding", d)
	}
	assertJSON(t, "the write of the note without text", writes[4].Body, `{"deletes":[5],"schema":`+schema+`,"distance_metric":"cosine_distance"}`)

	found, err := search.Query[note]("pasta").Semantic().Limit(10).Get(ctx)
	if got := noteTitles(t, found, err); !slices.Equal(got, []string{"How I make carbonara", "Spaghetti for dessert"}) {
		t.Errorf("found %q, want the notes at least 0.6 similar", got)
	}
	page, err := search.Query[note]("pasta").Semantic().Paginate(ctx, pagination.Page{Number: 1, Size: 1})
	if err != nil || page.Total() != 2 || !slices.Equal(titlesOf(page.Items()), []string{"How I make carbonara"}) {
		t.Errorf("the first page has %q of %d, %v, want the carbonara note of 2", titlesOf(page.Items()), page.Total(), err)
	}
	// A hybrid search keeps the neighbors at least 0.6 similar, and fuses
	// them with the BM25 matches in Go: the spaghetti note's 1/61 + 3/62
	// beats the carbonara note's 3/61, and the Japan note is left out...
	hybrid, err := search.Query[note]("pasta").Hybrid().Weights(1, 3).WhereEq("category", "dessert").Get(ctx)
	if got := noteTitles(t, hybrid, err); !slices.Equal(got, []string{"Spaghetti for dessert", "How I make carbonara"}) {
		t.Errorf("the hybrid search found %q, want the fused order without the Japan note", got)
	}
	past, err := search.Query[note]("pasta").Hybrid().Paginate(ctx, pagination.Page{Number: 3, Size: 1})
	if err != nil || past.Total() != 2 || len(past.Items()) != 0 {
		t.Errorf("page 3 of the hybrid search has %q of %d, %v, want none of 2", titlesOf(past.Items()), past.Total(), err)
	}
	queries := sent(http, "POST /v2/namespaces/searchtest_notes/query")
	// A semantic search reads the first 1,000 neighbors, which Laravel
	// ranks, counts, and pages...
	assertJSON(t, "the semantic search", queries[0].Body, `{"rank_by":["embedding","ANN",[1,0,0,1]],"limit":1000}`)
	assertJSON(t, "the paged semantic search", queries[1].Body, `{"rank_by":["embedding","ANN",[1,0,0,1]],"limit":1000}`)
	filter := `["category","Eq","dessert"]`
	text := `{"rank_by":["Sum",[["Sum",[["title","BM25","pasta"],["title","BM25","pasta",{"last_as_prefix":true}]]],["Sum",[["body","BM25","pasta"],["body","BM25","pasta",{"last_as_prefix":true}]]]]],"filters":` + filter + `,"limit":1000}`
	assertJSON(t, "the hybrid search", queries[2].Body, `{"queries":[`+text+`,{"rank_by":["embedding","ANN",[1,0,0,1]],"filters":`+filter+`,"limit":1000}]}`)

	// The posts have no embedding field, so Turbopuffer embeds their text
	// fields, joined, and the terms with TURBOPUFFER_EMBEDDING_MODEL...
	if d := sentDocument(t, sent(http, "POST /v2/namespaces/searchtest_posts"), "upsert_rows", 1.0); d["embedding_input"] != "Hello World\n\nhello-world\n\nA first post." {
		t.Errorf("wrote the first post as %v, want its text fields joined in embedding_input", d)
	}
	posts, err := search.Query[post]("pasta recipes").Semantic().Limit(10).Get(ctx)
	if got := searchedTitles(t, posts, err); !slices.Equal(got, []string{"Carbonara at home", "Weeknight dinners"}) {
		t.Errorf("found %q", got)
	}
	assertJSON(t, "the semantic search of posts", sent(http, "POST /v2/namespaces/searchtest_posts/query")[0].Body, `{"rank_by":["embedding_input","ANN",["Embed","pasta recipes"]],"limit":1000}`)

	// A semantic search's raw answer is its query's, and a hybrid search's
	// holds the BM25 query's answer and then the nearest neighbors'...
	raw, err := search.Query[note]("pasta").Semantic().Raw(ctx)
	if rows, _ := raw["rows"].([]any); err != nil || len(rows) != 3 {
		t.Errorf("the semantic search's raw answer is %v, %v, want its query's 3 rows", raw, err)
	}
	raw, err = search.Query[note]("pasta").Hybrid().Raw(ctx)
	if results, _ := raw["results"].([]any); err != nil || len(results) != 2 {
		t.Errorf("the hybrid search's raw answer is %v, %v, want the 2 queries' answers", raw, err)
	}

	// Matches that tie come newest key first, as on the database engine,
	// in a semantic search and in the semantic ranking of a hybrid one...
	tied.Store(true)
	found, err = search.Query[note]("pasta").Semantic().Get(ctx)
	if got := noteTitles(t, found, err); !slices.Equal(got, []string{"Spaghetti for dessert", "How I make carbonara"}) {
		t.Errorf("the semantic search found the tied notes as %q, want the newer first", got)
	}
	hybrid, err = search.Query[note]("pasta").Hybrid().Get(ctx)
	if got := noteTitles(t, hybrid, err); !slices.Equal(got, []string{"Spaghetti for dessert", "How I make carbonara"}) {
		t.Errorf("the hybrid search found the tied notes as %q, want the newer first", got)
	}

	client.Command("search:index").AssertSuccessful()
	writes = sent(http, "POST /v2/namespaces/searchtest_posts")
	assertJSON(t, "the posts' schema", writes[len(writes)-1].Body, `{"create_namespace":true,"distance_metric":"cosine_distance","schema":{"id":"uint","user_id":"int","title":{"type":"string","full_text_search":true},"slug":{"type":"string","full_text_search":true,"filterable":true},"body":{"type":"string","full_text_search":true},"published":"bool","created_at":"int","embedding_input":{"type":"string","embed":"openai/text-embedding-3-small","filterable":false}}}`)
}

func TestAHybridSearchOfAMissingIndexAnswersAsAnEmptyOne(t *testing.T) {
	for _, engine := range []struct {
		name      string
		configure func(cfg *config.Config)
		missing   func(req *httpclienttest.Request) (httpclienttest.Answer, bool)
	}{
		{"meilisearch", func(cfg *config.Config) {
			cfg.Search.Meilisearch = config.Meilisearch{Host: "http://meili.test", Key: "masterKey"}
		}, func(req *httpclienttest.Request) (httpclienttest.Answer, bool) {
			return httpclienttest.JSON(map[string]any{"message": "Index `searchtest_notes` not found.", "code": "index_not_found"}).WithStatus(404), routeOf(req) == "POST /multi-search"
		}},
		{"typesense", func(cfg *config.Config) {
			cfg.Search.Typesense = config.Typesense{Host: "typesense.test", Port: 8108, Protocol: "http", APIKey: "xyz"}
		}, func(req *httpclienttest.Request) (httpclienttest.Answer, bool) {
			var body struct {
				Searches []any `json:"searches"`
			}
			_ = json.Unmarshal(req.Body, &body)
			results := []any{}
			for range body.Searches {
				results = append(results, map[string]any{"code": 404, "error": "Not found."})
			}
			return httpclienttest.JSON(map[string]any{"results": results}), routeOf(req) == "POST /multi_search"
		}},
		{"turbopuffer", func(cfg *config.Config) {
			cfg.Search.Turbopuffer = config.Turbopuffer{APIKey: "tpuf_test", Region: "gcp-us-central1"}
		}, func(req *httpclienttest.Request) (httpclienttest.Answer, bool) {
			return httpclienttest.JSON(map[string]any{"status": "error", "error": "namespace not found"}).WithStatus(404), routeOf(req) == "POST /v2/namespaces/searchtest_notes/query"
		}},
		{"discard", func(cfg *config.Config) {}, nil},
	} {
		t.Run(engine.name, func(t *testing.T) {
			ctx, _, _ := vectorEngineClient(t, func(cfg *config.Config) {
				cfg.Search.Engine = engine.name
				engine.configure(cfg)
			}, func(req *httpclienttest.Request) httpclienttest.Answer {
				if engine.missing != nil {
					if answer, ok := engine.missing(req); ok {
						return answer
					}
				}
				return httpclienttest.JSON(map[string]any{"taskUid": 1, "status": "OK"})
			})

			// The guide reads both answers from results, which a missing
			// index has too, empty.
			raw, err := search.Query[note]("pasta").Hybrid().MinSimilarity(0.3).Raw(ctx)
			if err != nil {
				t.Fatal(err)
			}
			results, ok := raw["results"].([]any)
			if !ok || len(results) != 2 {
				t.Fatalf("the hybrid search's raw answer is %v, want a text and a semantic answer under results", raw)
			}
			text, semantic := results[0].(map[string]any), results[1].(map[string]any)
			if len(text) != 0 || len(semantic) != 0 {
				t.Errorf("the answers are %v and %v, want both empty", text, semantic)
			}
		})
	}
}
