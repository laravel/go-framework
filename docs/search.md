# Search

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [Search engines](#search-engines)
    - [Creating the indexes](#creating-the-indexes)
- [Making a model searchable](#making-a-model-searchable)
    - [Search tags](#search-tags)
    - [Naming the index](#naming-the-index)
    - [Documents with other fields](#documents-with-other-fields)
- [Searching](#searching)
    - [Filters and ordering](#filters-and-ordering)
    - [Loading relationships](#loading-relationships)
    - [Engine parameters](#engine-parameters)
- [Semantic search](#semantic-search)
    - [Embedding your models](#embedding-your-models)
    - [Searching by meaning](#searching-by-meaning)
    - [Hybrid search](#hybrid-search)
    - [Letting the engine embed](#letting-the-engine-embed)
- [Choosing what the index holds](#choosing-what-the-index-holds)
- [Keeping the index in sync](#keeping-the-index-in-sync)
    - [Queued syncing](#queued-syncing)
    - [Writing without syncing](#writing-without-syncing)
    - [Importing and flushing](#importing-and-flushing)
- [Custom engines](#custom-engines)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Most applications grow a search box sooner or later: a blog lets readers find posts, and a help desk lets agents find tickets. The `search` package adds full-text search to your models. You tag the fields a search should match, and `search.Query` returns the matching models, best match first, as ordinary models and paginators.

For example, a blog might tag its posts' titles and bodies, then search them from a handler with the terms the reader typed:

```go
posts, err := search.Query[models.Post](r.Query("q")).WhereEq("published", true).Paginate(r, r.Page(15))
```

Laravel searches with the `database` engine by default, which runs each search as a query on the model's own table, so search needs no other service. It matches text with `like` on every database, and uses the database's full-text index for long text on PostgreSQL, MySQL, and MariaDB. When your application needs more, such as typo tolerance or faster searches over millions of rows, you may switch to Meilisearch, Typesense, or Turbopuffer by changing one environment variable, without changing your searches.

<a name="configuration"></a>
## Configuration

Search needs no configuration beyond listing each searchable model. List a zero value of each one in `Searchable` in `bootstrap/app.go`:

```go
Searchable: []any{models.Post{}},
```

Laravel reads the model's search tags when the application starts. If a listed model has no search tags, or a tag Laravel doesn't know, such as `search:"filtr"`, `laravel.New` returns an error that names the field.

Laravel reads these environment variables. The defaults are right for most applications:

```ini
SEARCH_ENGINE=database
SEARCH_PREFIX=
SEARCH_QUEUE=false
```

`SEARCH_PREFIX` goes in front of every index's name, so two applications that share a search service don't share indexes. `SEARCH_QUEUE` moves syncing onto your queue, as [queued syncing](#queued-syncing) describes.

<a name="search-engines"></a>
### Search engines

The `database` engine is a good fit for most applications. Once your application needs a search service, set `SEARCH_ENGINE` to the service's engine, along with the service's variables. Each engine keeps its own index of your models, which Laravel keeps in sync as your application writes them.

To search with [Meilisearch](https://www.meilisearch.com), set its host and API key. A local server without a master key needs no key:

```ini
SEARCH_ENGINE=meilisearch
MEILISEARCH_HOST=http://127.0.0.1:7700
MEILISEARCH_KEY=masterKey
```

To search with [Typesense](https://typesense.org), set the server's host, port, protocol, and API key:

```ini
SEARCH_ENGINE=typesense
TYPESENSE_HOST=127.0.0.1
TYPESENSE_PORT=8108
TYPESENSE_PROTOCOL=http
TYPESENSE_API_KEY=xyz
```

To search with [Turbopuffer](https://turbopuffer.com), set your API key and your organization's region, which defaults to `gcp-us-central1`:

```ini
SEARCH_ENGINE=turbopuffer
TURBOPUFFER_API_KEY=tpuf_your_key
TURBOPUFFER_REGION=gcp-us-central1
```

The `discard` engine keeps nothing and finds nothing, for an environment that shouldn't write to your search service, such as a staging server that shares production's data.

Each engine reads its settings from your models' [search tags](#search-tags), so switching engines needs no other change. A few searches depend on what an engine can do:

- Turbopuffer ranks a search by its terms or by one field, never both, and every search has terms, so a search with `OrderBy` returns an error on Turbopuffer. Let relevance rank the matches there, or search with Meilisearch or Typesense when the order matters.
- Typesense keeps each model's key as the document's ID, as text. A search may compare the key with `WhereEq`, `WhereNe`, `WhereIn`, and `WhereNotIn` there, but can't sort by it or compare it with `WhereLt` and the other ranges.
- Without `Limit`, `Get` returns the first 1,000 matches on an engine that keeps an index. The database engine returns every match.
- Meilisearch adds each write to its index in the background, so a search may not find a post for a moment after `model.Create` returns.
- Meilisearch tolerates typos and matches the last word as the start of a longer word, so a search for "bread" may also find a post about breakfast.
- On Meilisearch and Turbopuffer, text matches that tie in relevance come in the engine's own order rather than newest key first. Semantic matches that tie come newest key first on every engine.

<a name="creating-the-indexes"></a>
### Creating the indexes

Meilisearch, Typesense, and Turbopuffer each need settings for your index, such as which fields a search may filter by. Laravel derives them from your search tags. Run `search:index` after you deploy, and whenever you change a model's search tags. It creates each index that's missing and updates its settings, and it changes nothing when they're up to date, so you may run it on every deploy:

```shell
laravel search:index
```

The command prints a line for each index, such as ``Index `posts` created.`` the first time and ``Index `posts` is up to date.`` once the index has the settings your tags ask for.

To sync only some models' indexes, pass their names, as in `laravel search:index Post`. Typesense and Turbopuffer also create a missing index on the first write, so an application works before anyone runs the command. Meilisearch creates one too, but rejects filters and sorts until `search:index` sets them. On Meilisearch, `search:index` waits for the index to apply its new settings, so searches that run after the command use them.

<a name="making-a-model-searchable"></a>
## Making a model searchable

<a name="search-tags"></a>
### Search tags

A searchable model is an ordinary [model](models.md) whose struct tags say how each field takes part in a search. In this example, a search matches a post's title and body, and may filter posts by their author, whether they're published, and when they were created:

```go
// models/post.go
package models

import "time"

type Post struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id" search:"filter"`
	Title     string    `json:"title" search:"text,weight=3"`
	Body      string    `json:"body" search:"fulltext"`
	Published bool      `json:"published" search:"filter"`
	CreatedAt time.Time `json:"created_at" search:"filter,sort"`
	UpdatedAt time.Time `json:"updated_at"`
}
```

| Tag | The field is | The database engine matches it with |
| --- | --- | --- |
| `text` | Text that a search matches anywhere, such as a title | `like '%word%'` for each word, ignoring case |
| `prefix` | Text that a search matches from its start, such as an email address or a slug | `like 'word%'` for each word, which can use an ordinary index |
| `fulltext` | Long text with a full-text index, such as a post's body | The database's full-text search, ranked by relevance |
| `weight=N` | Text whose matches rank above matches in lighter fields | Nothing, since `like` doesn't rank |
| `filter` | A value that searches filter by | Any condition on the column |
| `sort` | A value that searches sort by | `order by` the column |
| `embedding,dimensions=N` | A `db.Vector` column for [semantic search](#semantic-search) | Similarity to the terms' embedding |

Tags combine, as in `search:"filter,sort"`. A field tagged `text`, `prefix`, or `fulltext` must be a string, and every model needs at least one of them. Filters and sorts may tag strings, numbers, booleans, and `time.Time` fields.

A `fulltext` field needs a full-text index on the database engine. Create it in a migration with `table.FullText("body")`, as the [schema builder guide](schema.md#creating-indexes) describes. On SQLite, which has no full-text search, Laravel matches `fulltext` fields with `like` instead.

The index holds the model's key and its tagged fields, and nothing else. So a column you add later, such as `stripe_customer_id`, stays out of search until you tag it. The key is always in the index, and a search may filter by it without a tag. To let readers find a post by typing its ID, such as `1042`, tag the key `search:"text"`. A search whose terms are a number then matches the post with that key exactly.

<a name="naming-the-index"></a>
### Naming the index

The index is named after the model's table, with `SEARCH_PREFIX` in front, such as `posts`. If you'd like another name, define a `SearchIndex` method on the model:

```go
func (Post) SearchIndex() string {
	return "articles"
}
```

<a name="documents-with-other-fields"></a>
### Documents with other fields

Sometimes the index needs a value that isn't one of the model's columns, such as the name of a post's author, so readers can find Taylor's posts by typing "taylor". Define a `SearchDocument` method that returns a document struct, and put the search tags on the struct's fields instead of the model's. Each of the struct's fields is named in the index as a model's column would be, so `Author` is `author`:

```go
// models/post.go
type PostDocument struct {
	Title  string `search:"text,weight=3"`
	Body   string `search:"fulltext"`
	Author string `search:"text,filter"`
}

func (p Post) SearchDocument(ctx context.Context) (PostDocument, error) {
	return PostDocument{Title: p.Title, Body: p.Body, Author: p.User.Name}, nil
}

func (Post) SearchIndexed(q *model.Builder[Post]) *model.Builder[Post] {
	return q.With("user")
}
```

Laravel reads the rows it syncs through [`SearchIndexed`](#choosing-what-the-index-holds), so its `With` loads each post's user before `SearchDocument` reads it. When `search:import` sends 500 posts at a time, `With` loads their users in one query. A search filters by a document's field under its name, as in `WhereEq("author", "Taylor")`.

The database engine searches the model's table, so it matches only the document's text fields that are also the model's columns, such as `title` and `body`. A filter or an order on another field, such as `author`, returns an error on the database engine that names the field.
<a name="searching"></a>
## Searching

`search.Query` starts a search of a model for the terms you pass it, and `Paginate`, `SimplePaginate`, `Get`, `First`, and `Keys` run it. A search always needs terms, so a handler lists the newest posts with a [model query](models.md) when the search box is empty, and searches only when there's something to search for:

```go
// handlers/posts/index.go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/search"
	"go.laravel.com/web"

	"app/models"
)

func Index(r *web.Request) *web.Response {
	q := r.Query("q")
	if q == "" {
		posts, err := model.Query[models.Post]().WhereEq("published", true).Latest("created_at").Paginate(r, r.Page(15))
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(posts)
	}

	posts, err := search.Query[models.Post](q).WhereEq("published", true).Paginate(r, r.Page(15))
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(posts)
}
```

Laravel's default middleware turn a blank field into an empty string, so `r.Query("q")` is `""` when the reader submits an empty box. Searching for an empty or blank query returns an error that matches `search.ErrEmptyQuery`, which you may check with `errors.Is`.

Both branches return a `*pagination.Paginator[models.Post]`, the same paginator that [pagination](pagination.md) describes. A search's paginator keeps the request's whole query string in its links, so page 2 of `/posts?q=carbonara&sort=new` is `/posts?q=carbonara&sort=new&page=2`.

| Method | Returns |
| --- | --- |
| `Get(ctx)` | The matching models, best match first, up to `Limit(n)` |
| `First(ctx)` | The best match, or a `*db.NotFoundError`, which responds with a 404, when nothing matches |
| `Keys(ctx)` | The matching models' keys, without loading the models |
| `Paginate(ctx, page)` | A page of models with the number that match in all |
| `SimplePaginate(ctx, page)` | A page of models, without counting the matches |

Without an order, the database engine puts the closest full-text matches first on PostgreSQL, MySQL, and MariaDB. Matches that tie are sorted newest key first, so each match stays on the same page from one request to the next. On SQLite, which has no full-text ranking, every match is sorted newest key first.

When a reader types several words, such as "tomato soup", the database engine finds the posts that contain every word, in any order. Each word may match any of the text fields, so a post titled "Tomato" whose body mentions soup is a match. Each search service matches words in its own way:

- Meilisearch puts the posts with every word first. When fewer posts contain every word than the search asks for, Meilisearch also returns posts that are missing the last words, because its `matchingStrategy` defaults to `last`. To find only the posts with every word, pass `Options(map[string]any{"matchingStrategy": "all"})`, as [engine parameters](#engine-parameters) describes.
- Turbopuffer finds the posts that contain any of the words, and ranks the posts that match more of them higher. It matches whole words only, so "carb" doesn't find a post about carbonara.

<a name="filters-and-ordering"></a>
### Filters and ordering

A search takes the same filters and orders as a model query. `WhereEq`, `WhereNe`, `WhereLt`, `WhereLe`, `WhereGt`, and `WhereGe` compare a column with a value, and `WhereIn` and `WhereNotIn` compare it with a slice of values. `OrderBy`, `OrderByDesc`, `Latest`, and `Oldest` sort the matches in place of relevance, with ties sorted newest key first, and `Limit` keeps the first matches:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("published", true).
	WhereNe("user_id", user.ID).
	WhereGe("created_at", time.Now().AddDate(0, 0, -30)).
	Latest("created_at").
	Limit(20).
	Get(r)
```

A search filters only by the key and by fields tagged `filter`, and sorts only by the key and by fields tagged `sort`. A filter or an order on another column makes the search return an error that names the tag to add, such as ``add `filter` to the search tag of `models.Post`'s `Views` field``. The database engine could filter by any column, but it checks the tags anyway, so a search that works on your machine keeps working on an engine that keeps its own index.

Foreign keys are the most common filters, such as the `team_id` of a document in an application where each team sees only its own documents. Tag the key `search:"filter"` and filter by it:

```go
type Document struct {
	ID     int64  `json:"id"`
	TeamID int64  `json:"team_id" search:"filter"`
	Title  string `json:"title" search:"text"`
}

documents, err := search.Query[models.Document](terms).WhereEq("team_id", team.ID).Paginate(r, r.Page(15))
```

<a name="loading-relationships"></a>
### Loading relationships

A search returns ordinary models, so you may eager-load their [relationships](model-relationships.md) with `With`, as on a model query:

```go
posts, err := search.Query[models.Post](terms).With("user").Paginate(r, r.Page(15))
```

<a name="engine-parameters"></a>
### Engine parameters

Each search service has features Laravel doesn't wrap, such as Meilisearch's facets, which count the matches for each value of a field. Pass the service's own parameters with `Options`, which merges them into the request the search sends, and read the service's whole answer with `Raw`. In this example, a handler counts the matching posts by author:

```go
results, err := search.Query[models.Post](r.Query("q")).
	Options(map[string]any{"facets": []string{"user_id"}}).
	Raw(r)
if err != nil {
	return web.Fail(err)
}

return web.JSON(results["facetDistribution"])
```

`Raw` returns the service's JSON answer as a `map[string]any`. A parameter you pass with `Options` replaces Laravel's parameter of the same name, such as Meilisearch's `hitsPerPage`. A few parameters are other names for a parameter Laravel sends, such as Turbopuffer's `top_k`, which is another name for its `limit`. The service would reject one of them beside Laravel's, ignore it, or ignore Laravel's parameter instead, so the search returns an error that names Laravel's parameter, and you may set that parameter in `Options` instead. The database engine ignores `Options`, and on it `Raw` returns an error, because the database engine runs each search as a query of your table.

On Meilisearch and Turbopuffer, Laravel reads a [semantic](#searching-by-meaning) or [hybrid](#hybrid-search) search's first 1,000 matches and pages them itself. So the service's paging parameters, such as Meilisearch's `hitsPerPage` or Turbopuffer's `limit`, return an error in those searches. Use `Limit` or `Paginate` instead.

A semantic search's `Raw` returns one answer, as a text search's does. A hybrid search runs a text search and a semantic search on Meilisearch and Turbopuffer, and their facets count different matches, so `Raw` returns both answers in a `results` list, the text search's first. Typesense combines the two rankings in one search, so its hybrid `Raw` returns one answer. In this example, a handler reads the facets of both searches on Meilisearch:

```go
raw, err := search.Query[models.Post](r.Query("q")).
	Hybrid().
	Options(map[string]any{"facets": []string{"user_id"}}).
	Raw(r)
if err != nil {
	return web.Fail(err)
}

results := raw["results"].([]any)
text, semantic := results[0].(map[string]any), results[1].(map[string]any)

return web.JSON(map[string]any{"text": text["facetDistribution"], "semantic": semantic["facetDistribution"]})
```
<a name="semantic-search"></a>
## Semantic search

A text search finds the posts that contain the reader's words. Readers often describe what they want instead, though: a reader who types "pasta recipes" wants your post titled "How I make carbonara", which never says "pasta". Semantic search finds posts by meaning. An embedding model turns each post's text into an embedding, a list of numbers that places texts with similar meanings close together, and a search compares the embedding of the reader's terms with each post's.

<a name="embedding-your-models"></a>
### Embedding your models

Laravel stores each model's embedding in a vector column of its table. Add the column in a migration with the number of dimensions your embedding model returns, such as 1,536 for OpenAI's `text-embedding-3-small`. The column is nullable, because a post has no embedding until Laravel embeds it. To learn more about vector columns, check out the [schema builder guide's section on vector columns](schema.md#vector-columns):

```go
table.Vector("embedding", 1536).Nullable()
```

Then tag the model's `db.Vector` field with `embedding` and the same dimensions:

```go
type Post struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title" search:"text,weight=3"`
	Body      string    `json:"body" search:"fulltext"`
	Embedding db.Vector `json:"-" search:"embedding,dimensions=1536"`
	// ...
}
```

Laravel doesn't call an embedding provider itself, so your application supplies a `search.Embedder`, whose `Embed` method returns one embedding for each text it's given. In this example, `services/embedder.go` embeds texts with OpenAI's embeddings API:

```go
// services/embedder.go
package services

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/httpclient"
)

// Embedder embeds texts with OpenAI's text-embedding-3-small model.
type Embedder struct {
	APIKey string
}

func (e Embedder) Embed(ctx context.Context, texts []string) ([]db.Vector, error) {
	res, err := httpclient.Token(e.APIKey).
		JSON(map[string]any{"model": "text-embedding-3-small", "input": texts}).
		Post(ctx, "https://api.openai.com/v1/embeddings")
	if err != nil {
		return nil, err
	}
	if err := res.EnsureSuccessful(); err != nil {
		return nil, err
	}

	body, err := res.JSON[struct {
		Data []struct {
			Embedding db.Vector `json:"embedding"`
		} `json:"data"`
	}]()
	if err != nil {
		return nil, err
	}

	embeddings := make([]db.Vector, len(body.Data))
	for i, d := range body.Data {
		embeddings[i] = d.Embedding
	}

	return embeddings, nil
}
```

Register the embedder as `SearchEmbedder` in `bootstrap/app.go`. In this example, the embedder reads its API key from your `.env` file:

```go
// bootstrap/app.go
func Options() laravel.Options {
	env := config.ReadEnv(config.Root())

	return laravel.Options{
		SearchEmbedder: services.Embedder{APIKey: env.String("OPENAI_API_KEY", "")},
		// ...
	}
}
```

From then on, Laravel embeds a post each time it [syncs](#keeping-the-index-in-sync) the post, 100 posts at a time, and stores the embedding in the post's `embedding` column with a query, so storing it doesn't sync the post again. That includes the database engine: it keeps no index, but it still embeds each post after `model.Create` and after an update that changes a tagged field. To embed the posts you already have, run `search:import`, as [importing](#importing-and-flushing) describes.

By default, Laravel embeds a post's text fields, joined with blank lines. To embed something else, such as only the title of a post whose body is too long for your embedding model, define `SearchEmbeddingInput`. A model with `SearchEmbeddingInput` syncs on every update, because the text may come from any field:

```go
func (p Post) SearchEmbeddingInput() string {
	return p.Title
}
```

On the database engine, semantic search runs on PostgreSQL with the pgvector extension and on MariaDB 11.7 or later. Meilisearch, Typesense, and Turbopuffer keep each post's embedding in their index too, beside its tagged fields. Run `search:index` after you tag the embedding field, so the Meilisearch index has an embedder for the field and the Typesense collection has the field, then run `search:import` to send the posts' embeddings to the index.

<a name="searching-by-meaning"></a>
### Searching by meaning

Call `Semantic` to rank the posts by how close their embedding is to the terms' embedding, most similar first. Laravel embeds the terms with your embedder when the search runs. A semantic search doesn't match the posts' text at all, so in this example "pasta recipes" finds the carbonara post:

```go
posts, err := search.Query[models.Post]("pasta recipes").Semantic().Limit(10).Get(r)
```

Closeness is the cosine similarity of two embeddings, from 1 for the same meaning down toward 0 for unrelated texts. A semantic search keeps the posts whose similarity is at least 0.6. Pass `MinSimilarity` to keep only closer matches, or to let in more distant ones:

```go
posts, err := search.Query[models.Post](q).Semantic().MinSimilarity(0.75).Paginate(r, r.Page(15))
```

The right least similarity depends on your embedding model, because each model spreads its similarities differently. For example, on a blog's posts, the `all-MiniLM-L12-v2` model gave even its closest matches a similarity of about 0.56, so a semantic search with the default of 0.6 found nothing, while `bge-small-en-v1.5` gave its matches similarities from 0.47 to 0.74. To choose a value, run a few searches your readers would type with a low least similarity, look at the similarity where the matches stop making sense, and pass a value above it:

```go
posts, err := search.Query[models.Post](q).Semantic().MinSimilarity(0.45).Paginate(r, r.Page(15))
```

On Meilisearch and Turbopuffer, a semantic search ranks its first 1,000 matches, so it has at most 1,000 matches, as a hybrid search does, and a page past the last match is empty.

Filters, `With`, `Limit`, and every terminal work as they do for a text search. Similarity is the order, so a semantic search with `OrderBy`, `Latest`, or `Oldest` returns an error that names the conflict. A semantic search still needs terms, so handle an empty search box before calling `search.Query`, as [searching](#searching) describes.

<a name="hybrid-search"></a>
### Hybrid search

A semantic search can miss a post that contains the reader's exact words, such as a product code, and a text search misses posts that say the same thing in other words. A hybrid search combines both. Call `Hybrid`, and Laravel ranks the first 1,000 text matches and the first 1,000 semantic matches together, so posts that both rankings place high come first:

```go
posts, err := search.Query[models.Post](q).Hybrid().Paginate(r, r.Page(15))
```

Both rankings count the same by default. If you'd like meaning to count more, such as on a help center whose readers rarely know the right words, pass `Weights` with the text weight and the semantic weight:

```go
posts, err := search.Query[models.Post](q).Hybrid().Weights(1, 2).Paginate(r, r.Page(15))
```

`MinSimilarity` sets the least similarity of a hybrid search's semantic matches, so a post that's neither close in meaning nor contains the reader's words never appears. On the database engine, Meilisearch, and Turbopuffer, Laravel combines the two rankings by each post's position in them. Each engine ranks the text matches by its own measure of relevance, so the text ranking, and with it the order of a hybrid search, may differ from one engine to another. Typesense combines the rankings itself and applies the same least similarity. A hybrid search has at most 1,000 matches, and a page past the last match is empty, as it is for a text search.

<a name="letting-the-engine-embed"></a>
### Letting the engine embed

If you'd rather not call an embedding provider from your application, Meilisearch, Typesense, and Turbopuffer can embed your posts and the reader's terms themselves. Leave out the embedding field and `SearchEmbedder`, and tell the engine which model to use. `Semantic` and `Hybrid` then work as they do with your own embeddings.

On Typesense, set `TYPESENSE_EMBEDDING_MODEL` to a model Typesense runs, such as its built-in `ts/all-MiniLM-L12-v2`. Then run `search:index`, which adds an `embedding` field that Typesense computes from the post's text fields:

```ini
TYPESENSE_EMBEDDING_MODEL=ts/all-MiniLM-L12-v2
```

On Turbopuffer, set `TURBOPUFFER_EMBEDDING_MODEL` to one of [Turbopuffer's embedding models](https://turbopuffer.com/docs/embedding) available in your region. Laravel writes each post's text fields, joined with blank lines, to an `embedding_input` attribute that Turbopuffer embeds. Turbopuffer bills each token it embeds, so run `search:import` once to embed the posts you already have rather than on every deploy:

```ini
TURBOPUFFER_EMBEDDING_MODEL=nvidia/nemotron-3-embed-8b
```

On Meilisearch, add an embedder to the index's settings yourself, such as a Hugging Face or OpenAI embedder with a `documentTemplate` that names the post's fields, as [Meilisearch's AI-powered search guide](https://www.meilisearch.com/docs/capabilities/hybrid_search/getting_started) describes. Then set `MEILISEARCH_EMBEDDER` to the embedder's name:

```ini
MEILISEARCH_EMBEDDER=posts
```

A semantic search of a model with neither an embedding field nor the engine's variable returns an error that names both ways to add embeddings.

<a name="choosing-what-the-index-holds"></a>
## Choosing what the index holds

Most applications search only some of a model's rows, such as published posts. Define a `SearchIndexed` method on the model, which receives a query of the model's rows and filters it. The index holds exactly the rows the query returns, so a search never finds a draft, even without a `WhereEq("published", true)`:

```go
func (Post) SearchIndexed(q *model.Builder[Post]) *model.Builder[Post] {
	return q.WhereEq("published", true)
}
```

When an index needs syncing, as the [next section](#keeping-the-index-in-sync) describes, Laravel syncs a model after an update only when the update could change what the index holds. A model with only search tags syncs when an update changes a tagged field, so `model.Increment(r, &post, "views", 1)` on every page view doesn't sync. A model with `SearchIndexed` syncs on every update, because an update to any column might move the row in or out of the query. If you'd rather name the columns that matter, define `SearchNeedsReindex`, which receives the update's event and reports whether the update needs a sync:

```go
func (Post) SearchNeedsReindex(e model.Updated[Post]) bool {
	for _, column := range []string{"title", "body", "published"} {
		if _, ok := e.Changed(column); ok {
			return true
		}
	}

	return false
}
```

<a name="keeping-the-index-in-sync"></a>
## Keeping the index in sync

An engine that keeps its own index needs each write to reach it. Laravel syncs a searchable model after each `model.Create`, `model.Update`, `model.Save`, and `model.Delete`, once the write's transaction commits. A sync reads the model's row through `SearchIndexed`, so it sends the row when the query returns it, and removes the model from the index when the row is gone or the query leaves it out. The database engine reads your tables when each search runs, so it has no index to sync, and syncing only stores the embeddings of models with an [embedding field](#embedding-your-models).

Writes through a query, such as `db.Table("posts").Update` or `Insert`, don't dispatch model events, so sync their rows yourself with `search.Sync`. It takes a model, a slice of models, or a model query:

```go
_, err := db.Table("posts").Where("user_id", "=", user.ID).Update(r, db.Values{"published": false})
if err != nil {
	return web.Fail(err)
}

err = search.Sync(r, model.Query[models.Post]().WhereEq("user_id", user.ID))
```

`search.Sync` reads the rows again 500 at a time, so it also removes the rows a query deleted.

A sync can fail after the write has saved the row, such as when your search service is down. The write still succeeds, because the row is saved, and retrying it could save the row twice. So `model.Create` and the other writes return nil, inside or outside `db.Transaction`, and Laravel reports the sync's error to your application's error reporter. A [queued sync](#queued-syncing) that fails is retried as any failed job is. To send an index the rows it missed, run [`search:import`](#importing-and-flushing). `search.Sync` is different: you call it yourself, so it returns the sync's error.

<a name="queued-syncing"></a>
### Queued syncing

By default, Laravel syncs during the request that writes the model. We recommend setting `SEARCH_QUEUE=true` in production, so a sync runs on your [queue](queues.md) instead and a slow search service doesn't slow your responses:

```ini
SEARCH_QUEUE=true
```

A queued sync carries the model's key, and reads the row when a worker runs it, so the index gets the row as it is then. Laravel debounces each row's sync for 5 seconds: a post that autosaves ten times in a few seconds reaches the index once and carries its last saved content. A post that keeps saving still syncs at least once a minute. Debouncing needs a cache store that your workers share, such as `database` or `redis`, as every [debounced job](queues.md#debounced-jobs) does.

<a name="writing-without-syncing"></a>
### Writing without syncing

Sometimes you'll write many rows at once and sync them afterward, such as in a seeder. Pass the writes a context from `search.Muted`, and they won't sync:

```go
ctx = search.Muted(ctx)

for _, post := range posts {
	if err := model.Create(ctx, &post); err != nil {
		return err
	}
}
```

Your other listeners still receive the writes' events. `event.Muted` skips every listener, including syncing.

<a name="importing-and-flushing"></a>
### Importing and flushing

To send every row of a model to its index, such as after you tag a new field, run `search:import` with the model's name. It reads the rows that `SearchIndexed` returns, 500 at a time. With `SEARCH_QUEUE=true`, it queues a job for each 500 rows instead. The `--fresh` option removes every document from the index first:

```shell
laravel search:import Post
laravel search:import Post --fresh
```

To remove every document from a model's index, run `search:flush`. On Typesense and Turbopuffer, it deletes the model's collection or namespace, which the next write creates again:

```shell
laravel search:flush Post
```

To delete an index with its documents and settings, such as after you rename one with `SearchIndex`, run `search:delete-index` with the model's name or the index's name. `SEARCH_PREFIX` goes in front of an index's name, unless the name already starts with it:

```shell
laravel search:delete-index Post
laravel search:delete-index old_posts
```

For a model with an [embedding](#embedding-your-models), `search:import` embeds only the rows whose embedding column is NULL, and sends the other rows with the embeddings they already have, so importing again doesn't pay your embedding provider again. On the database engine, it only embeds those rows.

Each command touches only the one index it's given, so it never changes another application's indexes on a shared service.

<a name="custom-engines"></a>
## Custom engines

To search with a service Laravel doesn't ship an engine for, such as Algolia, implement `search.Engine`. An engine stores documents and answers searches with keys. Laravel turns each search into a `search.Request`, and loads the models of the keys the engine returns, so an engine never sees a model or a query:

```go
type Engine interface {
	Upsert(ctx context.Context, index *search.Index, documents []search.Document) error
	Delete(ctx context.Context, index *search.Index, keys []any) error
	Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error)
	Flush(ctx context.Context, index *search.Index) error
	SyncIndex(ctx context.Context, index *search.Index) (created bool, err error)
	DeleteIndex(ctx context.Context, name string) error
}
```

The `search.Index` describes the model's tagged fields, so an engine can derive its settings from them, as Laravel's engines do. `SyncIndex` reports whether it created the index, which `search:index` prints. Register the engine by name in `SearchEngines` in `bootstrap/app.go`, and select it with `SEARCH_ENGINE=algolia`:

```go
SearchEngines: map[string]search.Engine{"algolia": algolia.New()},
```

A package registers an engine with `r.SearchEngine("algolia", algolia.New())` in its `Register` function instead. An engine in `SearchEngines` replaces a package's engine of the same name.
<a name="testing"></a>
## Testing

The database engine searches your test database, so a test can search the rows it creates. The exception is a `fulltext` field on MySQL or MariaDB, which can't search rows that haven't committed, and a test's rows never commit. Create those rows in a seeder that the test runs with [`laraveltest.SeedOnce`](testing.md#seeding-the-database), whose rows are committed.

To test what your application sends to an index, install the fake with `searchtest.New`. It keeps each index's documents in memory, syncs them after model writes as a real index does, and answers searches by matching the terms in each text field without regard to case:

```go
func TestPublishingAPostIndexesIt(t *testing.T) {
	client := tests.New(t)
	index := searchtest.New(client)
	post := client.Create(factories.Post, func(p *models.Post) { p.Published = false })

	client.Post(fmt.Sprintf("/posts/%d/publish", post.ID), nil).AssertRedirect("/posts")

	index.AssertIndexed(post)
}
```

The fake also has `AssertNotIndexed(post)`, `AssertNothingIndexed[models.Post]()`, and `Documents[models.Post]()`, which returns the documents in the index, each with the key and tagged fields under their columns.

The fake ranks semantic and hybrid searches by the documents' embeddings, as a real engine does. A test of a semantic search shouldn't call your embedding provider, so give the test's application an embedder of its own as its `SearchEmbedder`. In this example, `topicEmbedder` embeds each text as a vector that points at the topic the test gives the text. Each vector has 1,536 dimensions, because the post's embedding field is tagged `dimensions=1536`, and Laravel rejects an embedding of another size. Texts of the same topic have a similarity of 1, and texts of different topics a similarity of 0, so the test checks that "pasta" finds only the carbonara post:

```go
// topicEmbedder embeds each text as a vector that points at the text's
// topic, or at topic 0 for a text the test doesn't name.
type topicEmbedder map[string]int

func (e topicEmbedder) Embed(_ context.Context, texts []string) ([]db.Vector, error) {
	embeddings := make([]db.Vector, len(texts))
	for i, text := range texts {
		embeddings[i] = make(db.Vector, 1536)
		embeddings[i][e[text]] = 1
	}

	return embeddings, nil
}

func TestPastaFindsTheCarbonaraPost(t *testing.T) {
	embedder := topicEmbedder{
		"pasta": 1,
		"How I make carbonara\n\nGuanciale and eggs.": 1,
		"Chocolate cake\n\nA sweet dessert.":          2,
	}
	client := tests.New(t, laraveltest.OptionFunc(func(_ testing.TB, o *laravel.Options) {
		o.SearchEmbedder = embedder
	}))
	searchtest.New(client)
	client.Create(factories.Post, func(p *models.Post) { p.Title, p.Body = "How I make carbonara", "Guanciale and eggs." })
	client.Create(factories.Post, func(p *models.Post) { p.Title, p.Body = "Chocolate cake", "A sweet dessert." })

	posts, err := search.Query[models.Post]("pasta").Semantic().Get(client.Context())
	if err != nil || len(posts) != 1 || posts[0].Title != "How I make carbonara" {
		t.Errorf("found %v, %v, want only the carbonara post", posts, err)
	}
}
```

The embedder receives the text Laravel embeds for each post. By default, that's the post's text fields that aren't empty, in the order the struct declares them, joined with blank lines. A [document's](#documents-with-other-fields) text fields count too, including fields that aren't columns, such as `author`. A post with `SearchEmbeddingInput` is embedded as that method's text instead.
