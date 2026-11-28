# Search

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [Search engines](#search-engines)
    - [Creating indexes](#creating-indexes)
- [Making models searchable](#making-models-searchable)
    - [Search tags](#search-tags)
    - [Naming the index](#naming-the-index)
    - [Choosing which rows are searchable](#choosing-which-rows-are-searchable)
    - [Documents with other fields](#documents-with-other-fields)
- [Searching](#searching)
    - [Filtering and ordering](#filtering-and-ordering)
    - [Loading relationships](#loading-relationships)
    - [Pagination](#pagination)
    - [Empty searches](#empty-searches)
    - [How each engine matches](#how-each-engine-matches)
    - [Engine options](#engine-options)
- [Semantic search](#semantic-search)
    - [Embedding your models](#embedding-your-models)
    - [Searching by meaning](#searching-by-meaning)
    - [Hybrid search](#hybrid-search)
    - [Letting the engine embed](#letting-the-engine-embed)
- [Keeping the index in sync](#keeping-the-index-in-sync)
    - [Queueing syncs](#queueing-syncs)
    - [Writes that skip model events](#writes-that-skip-model-events)
    - [Pausing syncing](#pausing-syncing)
    - [Importing and flushing](#importing-and-flushing)
- [Custom engines](#custom-engines)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

The `search` package adds full-text and semantic search to your [models](models.md). For example, a blog might let readers search posts by title and body while showing only published entries. You tag the fields a search should read on your model, and `search.Query` returns the matching models, ready to filter, order, and paginate like any model query:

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

A handler then passes the reader's search terms to `search.Query` and returns a page of results:

```go
posts, err := search.Query[models.Post](r.Query("q")).
	WhereEq("published", true).
	Paginate(r, r.Page(15))
```

By default, Laravel uses the `database` engine, which runs each search directly against the model's table using `like` conditions and your database's full-text indexes on PostgreSQL, MySQL, and MariaDB. Because it requires no extra service and no separate copy of your data, it's the right choice for most applications.

When your application outgrows database search, such as when readers expect typo tolerance or a table holds millions of rows, you may switch to [Meilisearch](#meilisearch), [Typesense](#typesense), or [Turbopuffer](#turbopuffer) by changing your environment variables. These services keep a dedicated index of your searchable rows, and Laravel keeps that index [in sync](#keeping-the-index-in-sync) when your models change. Your model definitions and search queries stay the same across engines.

<a name="configuration"></a>
## Configuration

List a zero value of each searchable model in `Searchable` inside `bootstrap/app.go`:

```go
// bootstrap/app.go
Searchable: []any{models.Post{}},
```

Laravel validates each listed model's search tags when the application starts. If a listed model has no search tags or includes an unknown tag such as `search:"filtr"`, `laravel.New` returns an error naming the field.

Laravel reads your search settings from environment variables. The defaults work for most applications:

| Variable | Default | What it does |
| --- | --- | --- |
| `SEARCH_ENGINE` | `database` | Selects the search engine: `database`, `meilisearch`, `typesense`, `turbopuffer`, or `discard`. |
| `SEARCH_QUEUE` | `false` | Runs index syncs from a [queued job](#queueing-syncs) instead of during the request. |
| `SEARCH_PREFIX` | No prefix | Prepends text, such as `staging_`, to every index name and sync lock key so applications that share a search service or cache don't collide. |

<a name="search-engines"></a>
### Search engines

The `database` engine searches PostgreSQL, MySQL, MariaDB, and SQLite directly and needs no extra environment variables. When you want to disable indexing and searching, such as on a staging server that shares production's database, set `SEARCH_ENGINE=discard`. The `discard` engine stores nothing, finds nothing, and embeds nothing, so it never calls your [embedder](#embedding-your-models).

To use a dedicated search service, set `SEARCH_ENGINE` along with that service's credentials in your `.env` file.

<a name="meilisearch"></a>
#### Meilisearch

[Meilisearch](https://www.meilisearch.com) is an open-source search engine that you may self-host or run on Meilisearch Cloud. Set `SEARCH_ENGINE`, your server URL, and your master or API key:

```ini
SEARCH_ENGINE=meilisearch
MEILISEARCH_HOST=http://127.0.0.1:7700
MEILISEARCH_KEY=masterKey
```

`MEILISEARCH_HOST` defaults to `http://localhost:7700`. You may leave `MEILISEARCH_KEY` unset for a local server started without a master key.

<a name="typesense"></a>
#### Typesense

[Typesense](https://typesense.org) is an open-source search engine that you may self-host or run on Typesense Cloud. Set `SEARCH_ENGINE` along with your server's host, port, protocol, and API key:

```ini
SEARCH_ENGINE=typesense
TYPESENSE_HOST=127.0.0.1
TYPESENSE_PORT=8108
TYPESENSE_PROTOCOL=http
TYPESENSE_API_KEY=xyz
```

`TYPESENSE_HOST` defaults to `localhost`, `TYPESENSE_PORT` defaults to `8108`, and `TYPESENSE_PROTOCOL` defaults to `http`.

<a name="turbopuffer"></a>
#### Turbopuffer

[Turbopuffer](https://turbopuffer.com) is a hosted search engine built on object storage. Set `SEARCH_ENGINE`, your API key, and your region if it differs from the default `gcp-us-central1`:

```ini
SEARCH_ENGINE=turbopuffer
TURBOPUFFER_API_KEY=tpuf_your_key
TURBOPUFFER_REGION=gcp-us-central1
```

<a name="creating-indexes"></a>
### Creating indexes

Meilisearch, Typesense, and Turbopuffer each require an index per searchable model with settings that declare which fields to search, filter, and sort. Laravel derives those settings from your [search tags](#search-tags). Run `search:index` after deploying, or whenever you change a model's search tags, to create missing indexes and bring their settings up to date:

```shell
laravel search:index
```

The command prints ``Index `posts` created.`` for each new index, ``Index `posts` updated.`` when it changed an index's settings, and ``Index `posts` is up to date.`` when an index already matches your tags. Some changes can't be made to an existing index, such as changing a field's type on Typesense, so the command returns an error that tells you to delete the index, create it again, and import the rows. On Meilisearch, it waits until the engine finishes applying the new settings so searches that run right after a deploy use them. Running the command again changes nothing, so you may run it on every deploy before `search:import`.

To create or update indexes for specific models, pass their names:

```shell
laravel search:index Post
```

Typesense and Turbopuffer also create a missing index on the first write, while Meilisearch rejects filters and sorts until `search:index` pushes its settings. On the `database` and `discard` engines, which keep no indexes, `search:index` and `search:delete-index` report that there's no index to create or delete. Because these engines have no index to look up, `search:delete-index` succeeds there for any name, so a deploy script that deletes an old index, such as `search:delete-index old_posts` after a rename, runs on every engine. On Meilisearch, Typesense, and Turbopuffer, a name that's neither a searchable model nor an existing index, such as a misspelled `Posst`, returns an error that lists the searchable models.

A search of an index that doesn't exist finds nothing instead of returning an error, so a new application can search before its first post is saved. The same happens when `SEARCH_PREFIX` differs between the application that writes the index and the one that searches it. If searches come back empty after a deploy, check that `search:index` printed the index names you expect.

To delete an index along with all of its documents and settings, such as after renaming an index with `SearchIndex`, run `search:delete-index` with the model's name or the index's name. `SEARCH_PREFIX` is added automatically unless the name already starts with it:

```shell
laravel search:delete-index Post
laravel search:delete-index old_posts
```

If a model's index doesn't exist, the command reports that there's nothing to delete. A name that matches no searchable model and no index fails with an error listing your searchable models, so a typo never looks like a successful delete.

<a name="making-models-searchable"></a>
## Making models searchable

To make a model searchable, add `search` struct tags to the fields that searches read and list a zero value of the model in `Searchable` in `bootstrap/app.go`:

```go
// models/post.go
package models

type Post struct {
	ID        int64  `json:"id"`
	Title     string `json:"title" search:"text"`
	Published bool   `json:"published" search:"filter"`
}
```

<a name="search-tags"></a>
### Search tags

A search reads only the fields you tag, so untagged columns such as `stripe_customer_id` stay out of your index. Tagging a field `text` matches search terms anywhere in the field, which fits short text such as a title or a name where readers may type any part of it.

Other text fields benefit from a different match strategy. For example, an email address should match from its start so `taylor@` finds `taylor@laravel.com` while `aylor` doesn't, and a long bio or article body should use a full-text index so the database finds words without scanning every character:

```go
// models/user.go
package models

type User struct {
	ID    int64  `json:"id"`
	Name  string `json:"name" search:"text"`
	Email string `json:"email" search:"prefix"`
	Bio   string `json:"bio" search:"fulltext"`
}
```

Filtering and ordering also require tags, because a search can only filter and sort on fields that the index tracks. Combine tags with commas, such as `search:"filter,sort"` or `search:"text,filter"`.

Each search tag controls how the index treats that field:

| Tag | The field is | Database engine behavior |
| --- | --- | --- |
| `text` | Text that matches when it contains the terms anywhere. | `like '%word%'` for each word, ignoring case. |
| `prefix` | Text that matches when it starts with the terms, such as an email address or slug. | `like 'word%'` for each word, which can use a standard index. |
| `fulltext` | Long text that matches by word through a full-text index. | Full-text search ranked by relevance. |
| `weight=N` | Text whose matches rank higher than lighter fields on engines that rank by weight. | Ignored, because `like` doesn't rank matches. |
| `filter` | A value that a search may filter on. | Any comparison condition on the column. |
| `sort` | A value that a search may sort by. | `order by` on the column. |
| `embedding,dimensions=N` | A `db.Vector` column for [semantic search](#semantic-search). | Cosine similarity against the terms' embedding. |

On the `database` engine, a `fulltext` field requires a full-text index on PostgreSQL, MySQL, and MariaDB. Create it in a migration with [`table.FullText`](schema.md#creating-indexes):

```go
table.Text("body")
table.FullText("body")
```

SQLite has no full-text indexes, so `table.FullText` makes the migration fail there, and on SQLite Laravel matches `fulltext` fields with `like` instead. If your application runs on SQLite in development and on another database in production, add the full-text index only on the other databases by checking the connection's dialect:

```go
// database/migrations/2026_11_20_090000_create_posts_table.go
func createPostsTable(ctx context.Context) error {
	return schema.Create(ctx, "posts", func(table *schema.Blueprint) {
		table.ID()
		table.String("title")
		table.Text("body")
		table.Timestamps()

		if db.From(ctx).Dialect() != db.SQLite {
			table.FullText("body")
		}
	})
}
```

Fields tagged `text`, `prefix`, or `fulltext` must be strings, and every searchable model needs at least one of them. `filter` and `sort` tags apply to strings, numbers, booleans, `time.Time` fields, and types that marshal to text, such as a `uuid.UUID`. The model's primary key is always stored in the index, and searches may filter or sort by it without a tag.

To let readers find a post by typing its key, such as `1042` or a UUID, tag the key `search:"text"`. A query that is exactly a row's key then finds that row first on every engine, followed by the posts whose text matches the query. Only the whole key matches, so `104` doesn't find post 1042, and the first characters of a UUID don't find its row. If the search has an order of its own, such as `Latest("created_at")`, the row takes its place in that order instead of coming first. A hybrid search also puts the row first, while a semantic search compares only meaning, so it doesn't look for the key.

<a name="naming-the-index"></a>
### Naming the index

By default, each searchable model's index is named after its table, with `SEARCH_PREFIX` in front. On the `database` engine, the index is the table itself. If you'd like a different index name, such as when two models share one table, define a `SearchIndex` method on the model:

```go
func (Post) SearchIndex() string {
	return "articles"
}
```

<a name="choosing-which-rows-are-searchable"></a>
### Choosing which rows are searchable

By default, every row in the model's table is searchable. When only some rows should appear in search results, such as published posts and never drafts, define a `SearchIndexed` method on the model. It receives the model's query and narrows it. Every search, sync, and import starts from the query it returns, so drafts never appear even without `WhereEq("published", true)`:

```go
func (Post) SearchIndexed(q *model.Builder[Post]) *model.Builder[Post] {
	return q.WhereEq("published", true)
}
```

Because `SearchIndexed` uses an ordinary model query, it supports any condition as well as eager loading with `With`.

<a name="documents-with-other-fields"></a>
### Documents with other fields

Sometimes a search needs a value that lives outside the model's table, such as the name of a post's author, so that searching for `taylor` finds Taylor's posts. Define a `SearchDocument` method that returns a document struct, and place the `search` tags on the document struct's fields instead of the model's.

Each document field uses its column name in the index, so `Author` becomes `author`. Eager-load the relationship inside [`SearchIndexed`](#choosing-which-rows-are-searchable) so syncs and 500-row imports load each post's author in one query before `SearchDocument` reads it:

```go
// models/post.go
package models

import (
	"context"

	"go.laravel.com/model"
)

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

Filter on a document field using its index name:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("author", "Taylor").
	Get(r)
```

Because `SearchDocument` can read any field on the model, every update to the post triggers a sync unless you define [`SearchNeedsReindex`](#keeping-the-index-in-sync).

A model with a document struct tags every field a search reads on the document struct, including the key. For example, to let a search for a ticket's UUID find the ticket, add the key to the document struct and tag it `text`. A filter on the key still compares the ticket's `ID`, so it takes a `uuid.UUID`:

```go
type TicketDocument struct {
	ID      uuid.UUID `search:"text"`
	Subject string    `search:"text"`
}

func (t Ticket) SearchDocument(ctx context.Context) (TicketDocument, error) {
	return TicketDocument{ID: t.ID, Subject: t.Subject}, nil
}
```

An update to the related model doesn't sync the post, because the post's row didn't change. For example, when Taylor changes his name, his posts keep the old author name in the index. Sync them after saving the user, such as in the handler that updates the profile:

```go
if err := model.Save(r, &user); err != nil {
	return web.Fail(err)
}

err := search.Sync(r, model.Query[models.Post]().WhereEq("user_id", user.ID))
```

The `database` engine queries the model's table directly, so it matches only document text fields that are also columns of that table, such as `title` and `body` above. Filtering or sorting on a non-column document field such as `author` returns an error on the `database` engine naming the field.

<a name="searching"></a>
## Searching

Call `search.Query` with the model type and the terms to look for, then run it with a terminal method such as `Get`, `First`, `Keys`, `Paginate`, or `SimplePaginate`. For example, this handler reads the `q` query parameter and returns the matching posts as JSON:

```go
// handlers/posts/index.go
package posts

import (
	"go.laravel.com/search"
	"go.laravel.com/web"

	"app/models"
)

func Index(r *web.Request) *web.Response {
	posts, err := search.Query[models.Post](r.Query("q")).Get(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(posts)
}
```

Each terminal method controls how much data Laravel returns:

| Method | Returns |
| --- | --- |
| `Get(ctx)` | The matching models, best match first, up to `Limit(n)`. |
| `First(ctx)` | The best match, or a `*db.NotFoundError`, which responds with a `404`, when nothing matches. |
| `Keys(ctx)` | The matching models' primary keys without loading the models. |
| `Paginate(ctx, page)` | A page of models along with the total match count. |
| `SimplePaginate(ctx, page)` | A page of models without counting total matches. |

On Meilisearch, Typesense, and Turbopuffer, calling `Get` without `Limit` returns at most the first 1,000 matches, while the `database` engine returns every match. To browse more than 1,000 results, [paginate](#pagination) the search.

<a name="filtering-and-ordering"></a>
### Filtering and ordering

A search accepts the same filter conditions and order clauses as a model query. Use `WhereEq`, `WhereNe`, `WhereLt`, `WhereLe`, `WhereGt`, and `WhereGe` to compare a column with a value, and `WhereIn` or `WhereNotIn` to compare against a slice of values. Use `OrderBy`, `OrderByDesc`, `Latest`, and `Oldest` to sort matches instead of ranking by relevance, breaking ties newest key first, and call `Limit` to cap the number of matches:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("published", true).
	WhereNe("user_id", user.ID).
	WhereGe("created_at", time.Now().AddDate(0, 0, -30)).
	Latest("created_at").
	Limit(20).
	Get(r)
```

Sort by fields that always have a value, such as `created_at`. Engines place a missing value in different spots: PostgreSQL puts rows without a value last in an ascending order and first in a descending one, MySQL, MariaDB, and SQLite do the reverse, and Meilisearch and Typesense put them last in both orders. So `OrderByDesc("rating")` on a `*int64` rating may list unrated posts first on PostgreSQL and last on Meilisearch.

Foreign keys are among the most common filters, such as scoping documents to the current team in a multi-tenant application. Tag the foreign key `search:"filter"` and filter by it on every search:

```go
type Document struct {
	ID     int64  `json:"id"`
	TeamID int64  `json:"team_id" search:"filter"`
	Title  string `json:"title" search:"text"`
}

documents, err := search.Query[models.Document](terms).
	WhereEq("team_id", team.ID).
	Paginate(r, r.Page(15))
```

Some filters apply only when the reader asks for them, such as a category picked from a menu beside the search box. Pass the condition and a function that adds the filter to `When`, which calls the function only when the condition is true, so the search keeps one chain instead of reassigning a variable:

```go
category := r.Query("category")

posts, err := search.Query[models.Post](r.Query("q")).
	WhereEq("published", true).
	When(category != "", func(q *search.Builder[models.Post]) *search.Builder[models.Post] {
		return q.WhereEq("category", category)
	}).
	Paginate(r, r.Page(15))
```

Pass each filter a value that matches the field's type, such as any integer for `team_id` or a `bool` for `published`. A `time.Time` field also accepts an RFC 3339 string such as `2026-11-01T00:00:00Z`, and a field whose type marshals to text, such as a `uuid.UUID`, also accepts its text, so you may filter by a date or a UUID read from the query string without parsing it first. A value of any other type returns an error naming the type to pass, because comparing a number with text would match nothing on some engines and every row on others.

To find rows whose field is null, such as posts that were never edited, pass `nil` to `WhereEq`, and pass `nil` to `WhereNe` to find rows whose field is set. Comparisons treat null as SQL does on every engine, so `WhereNe("category", "dinner")` leaves out posts without a category:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("edited_at", nil).
	Get(r)
```

Each `Where` method adds a condition that every match must pass. When a search needs either of two conditions, such as posts that are published or that the reader wrote, pass `search.Or` to `Where`. `search.Eq`, `search.Ne`, `search.Lt`, `search.Le`, `search.Gt`, `search.Ge`, `search.In`, and `search.NotIn` build the same conditions as the `Where` methods, `search.And` groups conditions that must all pass, and `search.Not` keeps the rows a condition doesn't. In this example, a reader sees published posts and their own drafts, but never posts by authors they muted:

```go
posts, err := search.Query[models.Post](terms).
	Where(search.Or(
		search.Eq("published", true),
		search.Eq("user_id", user.ID),
	)).
	Where(search.Not(search.In("user_id", mutedIDs))).
	Get(r)
```

When you build a group from a slice, such as one `search.Eq` for each category a reader picked, the list of conditions may end up empty. An empty `search.And` keeps every post, because no condition fails, and an empty `search.Or` keeps none, because no condition passes. So a reader who picked no categories gets no results from `search.Or`. If you'd rather show every post when nothing is picked, leave the `Where` out:

```go
var picked []search.Filter
for _, category := range categories {
	picked = append(picked, search.Eq("category", category))
}

s := search.Query[models.Post](terms)
if len(picked) > 0 {
	s = s.Where(search.Or(picked...))
}
```

A search may filter only by the key and by fields tagged `filter`, and sort only by the key and by fields tagged `sort`. Filtering or sorting on any other column returns an error naming the tag to add, such as ``add `filter` to the search tag of `models.Post`'s `Views` field``. The `database` engine enforces these tags too, so searches that work locally keep working on a dedicated search service.

Meilisearch, Typesense, and Turbopuffer limit filtering and ordering in their own ways:

- Typesense compares string fields only for equality, so a range of a string field, such as `WhereLt("category", "m")`, returns an error there, while the `database` engine and Meilisearch compare the text. On Typesense, filter strings with `WhereEq`, `WhereNe`, `WhereIn`, and `WhereNotIn`.
- Typesense stores each row's key as the document's text `id`. A search on Typesense may filter the key only with `WhereEq`, `WhereNe`, `WhereIn`, and `WhereNotIn`, and can't sort by the key or compare it with range operators such as `WhereLt`. Tag another field `sort`, such as `created_at`, and sort by that field instead.
- Typesense has no filter for a missing value, so `WhereEq(column, nil)` and `WhereNe(column, nil)` return an error there. Filter by a field that's never null instead, such as an `edited` boolean. For the same reason, Typesense can't leave out null values from `WhereNe`, `WhereNotIn`, or `search.Not` on a string field that may be `nil`, such as a `*string`, so those return an error too.
- Turbopuffer ranks a query either by text relevance or by one field, never both, and every search has terms. Calling `OrderBy`, `OrderByDesc`, `Latest`, or `Oldest` on Turbopuffer returns an error explaining why. Let Turbopuffer rank results by relevance, or use a model query when you need rows in a fixed order.

<a name="loading-relationships"></a>
### Loading relationships

Because a search returns ordinary models, you may eager-load their [relationships](model-relationships.md) with `With`, as you would on a model query:

```go
posts, err := search.Query[models.Post](terms).
	With("user").
	Paginate(r, r.Page(15))
```

To eager-load a relationship on every search of the model, call `With` inside [`SearchIndexed`](#choosing-which-rows-are-searchable).

<a name="pagination"></a>
### Pagination

To paginate search results, call `Paginate` or `SimplePaginate`. Both return the same `*pagination.Paginator` and `*pagination.SimplePaginator` types described in the [pagination guide](pagination.md). Their page links keep the request's entire query string, so page 2 of `/posts?q=carbonara&sort=new` links to `/posts?q=carbonara&sort=new&page=2`:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("published", true).
	Paginate(r, r.Page(15))
```

`Paginate` counts every matching row so it can display the total number of pages. If you only need previous and next links, call `SimplePaginate` to skip the count.

Meilisearch and Turbopuffer page through at most the first 10,000 results of a search, so `Paginate` stops there. Meilisearch's default limit is 1,000, so `search:index` raises it to 10,000 in each index's settings.

<a name="empty-searches"></a>
### Empty searches

Every search requires terms. Running a search with an empty or blank query returns an error matching `search.ErrEmptyQuery`, which you may check with `errors.Is`. If a handler passes that error to `web.Fail`, the visitor gets a `422` response with the message "Enter something to search for.", and Laravel doesn't report the error, because the visitor caused it.

When a search box may be empty, such as on a visitor's first visit to an index page, check the query string before calling `search.Query`. Laravel's default middleware turns blank query parameters into `""`, so checking `q == ""` catches both missing and whitespace-only values. For example, this handler lists the newest published posts until the reader enters a query:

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
		posts, err := model.Query[models.Post]().
			WhereEq("published", true).
			Latest("created_at").
			Paginate(r, r.Page(15))
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(posts)
	}

	posts, err := search.Query[models.Post](q).
		WhereEq("published", true).
		Paginate(r, r.Page(15))
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(posts)
}
```

Both branches return a `*pagination.Paginator[models.Post]`.

The `422` response for an empty search has no field errors, so a form can't show the message beside the search box. If your search box is a form, such as an Inertia page that submits `q`, validate `q` with `rule.Required` before searching. Laravel then sends the reader back to the form with the error under the search box, as it does when a form fails [validation](validation.md), and `search.ErrEmptyQuery` stays a safety net for JSON endpoints:

```go
// handlers/posts/search.go
package posts

import (
	"go.laravel.com/inertia"
	"go.laravel.com/search"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type SearchPosts struct {
	Q string `json:"q"`
}

func (SearchPosts) Rules() validation.Rules {
	return validation.Rules{
		"q": {rule.Required, rule.Max(100)},
	}
}

func Search(r *web.Request) *web.Response {
	form, err := r.Validate[SearchPosts]()
	if err != nil {
		return web.Fail(err)
	}

	posts, err := search.Query[models.Post](form.Q).Paginate(r, r.Page(15))
	if err != nil {
		return web.Fail(err)
	}

	return inertia.Render("Posts/Search", inertia.Props{"posts": posts})
}
```

<a name="how-each-engine-matches"></a>
### How each engine matches

Your searches run unchanged across every engine, but each engine decides which rows match and how to rank them. After switching engines, the same search may return a few extra posts or order the same posts differently:

- The `database` engine matches a row when every word in the search terms matches at least one text column, in any order and ignoring case. Searching for "tomato soup" or "soup tomato" finds both a post titled "Tomato soup" and a post titled "Tomato" whose body mentions "soup", but not a post about "tomato sauce". Without an explicit order, PostgreSQL, MySQL, and MariaDB put the best `fulltext` matches first and break ties newest key first so results stay on the same page across requests. SQLite sorts every match newest key first.
- The database itself also changes what matches. PostgreSQL stems the English words of `fulltext` fields, so "baking" finds a body that says "baked". MySQL and MariaDB ignore accents, so "creme" finds "Crème brûlée". SQLite ignores case only for ASCII letters, so "éclair" doesn't find "Éclair".
- Meilisearch tolerates typos and matches the last word as a prefix, so "bread" may also find "breakfast". By default it uses the `last` matching strategy: when fewer posts contain every word than the search requests, it drops trailing words until posts match, so "tomato soup" may also find "tomato sauce". To require every word, pass `Options(map[string]any{"matchingStrategy": "all"})`.
- Typesense matches every word as a prefix and tolerates typos. When no post contains every word, it drops words until some posts match. Typesense reads a query of `*` as "match everything", so a reader who searches for `*` gets every post.
- Turbopuffer finds posts that contain any of the words and ranks posts matching more words higher by BM25 score. It matches the last word as the start of a longer word, as a reader types, so "carb" finds "carbonara", and matches the other words whole. Turbopuffer doesn't tolerate typos, so "carbonra" finds nothing.

On the `database` engine, text matches that tie in relevance come newest key first. On Meilisearch, Typesense, and Turbopuffer, tied text matches come in the engine's own order.

<a name="engine-options"></a>
### Engine options

Each search service offers features that Laravel doesn't wrap, such as Meilisearch's facets for counting matches per field value. Pass the service's own parameters with `Options`, which merges them into the outgoing request, and call `Raw` when you need the service's full JSON response as a `map[string]any`. In this example, a handler counts matching posts by author:

```go
results, err := search.Query[models.Post](r.Query("q")).
	Options(map[string]any{"facets": []string{"user_id"}}).
	Raw(r)
if err != nil {
	return web.Fail(err)
}

return web.JSON(results["facetDistribution"])
```

A semantic search's `Raw` returns one answer, as a text search does. On Meilisearch, Typesense, and Turbopuffer, a hybrid search runs a text search and a semantic search together, so `Raw` returns both answers under `results`. The text answer comes first. On Typesense, each answer is the first page of 250 matches. In this example, a handler reads the facets from both searches on Meilisearch:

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

return web.JSON(map[string]any{
	"text":     text["facetDistribution"],
	"semantic": semantic["facetDistribution"],
})
```

An option that filters, such as Meilisearch's `filter` or Typesense's `filter_by`, narrows the search further, so it applies on top of your `Where` conditions instead of replacing them. Laravel pages every search itself from `Limit` and `Paginate`, so passing a paging option such as Meilisearch's `hitsPerPage`, Typesense's `per_page`, or Turbopuffer's `top_k` returns an error. Size the results with `Limit` or `Paginate` instead.

`Raw` returns only the engine's response. When the query is a row's [key](#search-tags), the engine's response leaves that row out, because the engine doesn't search keys, while `Get` and `Paginate` put the row first.

The `database` engine ignores `Options` and returns an error from `Raw`, because it runs each search directly against your database table. A filter passed in `Options` doesn't narrow a search there either. To combine conditions in a way that works on every engine, pass them to `Where` and group them with `search.Or` and `search.And`. For example, this search finds published posts in either of two categories:

```go
posts, err := search.Query[models.Post](terms).
	WhereEq("published", true).
	Where(search.Or(search.Eq("category", "go"), search.Eq("category", "rust"))).
	Get(r)
```

<a name="semantic-search"></a>
## Semantic search

A text search finds posts that contain the reader's words, but readers often describe what they want in different words. Someone typing "pasta recipes" wants your post titled "How I make carbonara" even though it never uses the word "pasta".

Semantic search matches posts by meaning. An embedding model converts each post's text into an embedding, a list of numbers that places texts with similar meanings close together, and each search compares the reader's terms against the stored embeddings.

<a name="embedding-your-models"></a>
### Embedding your models

Laravel stores each model's embedding in a vector column on its table. Add the column in a migration with the number of dimensions your embedding model produces, such as 1,536 for OpenAI's `text-embedding-3-small`. Make the column nullable because a post has no embedding until Laravel embeds it. To learn more about vector columns and vector indexes, check out the [schema builder guide's section on vector columns](schema.md#vector-columns):

```go
table.Vector("embedding", 1536).Nullable()
```

On PostgreSQL, you may also add an HNSW index, so semantic searches don't compare the terms' embedding with every row. Call `.Index()` on the vector column, or call `table.VectorIndex("embedding")` to index a column that already exists, as the [schema builder guide's section on vector columns](schema.md#vector-columns) describes. Keep the column nullable. Other databases may not support a vector index on it.

```go
table.Vector("embedding", 1536).Nullable().Index()
```

Next, add a `db.Vector` field to your model and tag it with `embedding` and the matching dimension count:

```go
// models/post.go
package models

import "go.laravel.com/db"

type Post struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title" search:"text,weight=3"`
	Body      string    `json:"body" search:"fulltext"`
	Embedding db.Vector `json:"-" search:"embedding,dimensions=1536"`
	// ...
}
```

A model with a [document struct](#documents-with-other-fields) keeps its untagged `db.Vector` field, because Laravel stores each embedding in the model's column, and the `embedding` tag goes on a `db.Vector` field of the document struct with the same column name. Your `SearchDocument` may leave that field empty, because Laravel fills it from the model's column:

```go
type Post struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Embedding db.Vector `json:"-"`
	// ...
}

type PostDocument struct {
	Title     string    `search:"text,weight=3"`
	Body      string    `search:"fulltext"`
	Author    string    `search:"text,filter"`
	Embedding db.Vector `search:"embedding,dimensions=1536"`
}
```

Laravel doesn't call an embedding provider itself, so your application supplies a `search.Embedder` whose `Embed` method returns one `db.Vector` per input text in the same order. For example, `services/embedder.go` calls OpenAI's embeddings API:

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

Register the embedder as `SearchEmbedder` in `bootstrap/app.go`, reading `OPENAI_API_KEY` from your `.env` file:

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

Once registered, Laravel embeds a post whenever it [syncs](#keeping-the-index-in-sync), at most 100 posts per call, and saves each embedding to the `embedding` column with a query that doesn't trigger another sync. That includes the `database` engine, which maintains no separate index but still embeds posts after `model.Create` and after any update that changes a tagged field. To embed posts that already exist in your database, run [`search:import`](#importing-and-flushing).

By default, Laravel embeds only the post's text fields tagged `text`, `prefix`, or `fulltext`, on the model or on its [document struct](#documents-with-other-fields), skipping empty ones and joining the rest with blank lines. A field without a search tag, such as a user's password, is never embedded or sent to the index. If you want to embed different text, such as only the title when a post body exceeds your embedding model's token limit, define `SearchEmbeddingInput`. Because Laravel can't tell which fields `SearchEmbeddingInput` reads, defining it causes the model to sync on every update unless you also define [`SearchNeedsReindex`](#keeping-the-index-in-sync):

```go
func (p Post) SearchEmbeddingInput() string {
	return p.Title
}
```

When the text to embed is blank, Laravel skips calling your embedder and stores `NULL`, so semantic searches don't return that post.

On the `database` engine, semantic search requires PostgreSQL with the pgvector extension or MariaDB 11.7 or later. On Meilisearch, Typesense, and Turbopuffer, run `search:index` after tagging the embedding field so the index includes the vector field, then run `search:import` to send your posts' embeddings to the index.

<a name="searching-by-meaning"></a>
### Searching by meaning

Call `Semantic` to rank posts by how close their stored embedding is to the embedding of the reader's terms, most similar first. Laravel embeds the terms when the search runs and doesn't match the post's text directly, so "pasta recipes" finds the carbonara post:

```go
posts, err := search.Query[models.Post]("pasta recipes").
	Semantic().
	Limit(10).
	Get(r)
```

Closeness is measured by cosine similarity, where 1 represents identical meaning and values fall toward 0 for unrelated text. By default, a semantic search keeps posts whose similarity is at least `0.6` and puts equally similar posts newest key first on every engine. Pass `MinSimilarity` to tighten or relax that cutoff:

```go
posts, err := search.Query[models.Post](q).
	Semantic().
	MinSimilarity(0.75).
	Paginate(r, r.Page(15))
```

Because each embedding model distributes cosine similarity scores differently, you'll usually need to tune `MinSimilarity` for your model. OpenAI's `text-embedding-3-small` rarely scores a short query above about `0.54`, even against a closely related post, so the `0.6` default returns nothing with the embedder above. `all-MiniLM-L12-v2` often scores closely related posts around `0.56`, and `bge-small-en-v1.5` scores most matches between `0.47` and `0.74`. Scores also vary with your text. In one set of short posts, Turbopuffer's `nvidia/nemotron-3-embed-8b` scored the right post between `0.44` and `0.56` and the wrong ones between `0.06` and `0.28`. Short documents score lower than long ones, because a sentence carries less of a topic than an article does. With posts a sentence long, the same model found only one of three carbonara posts for "carbonara" at `0.45`, and nothing for "pasta recipes" even at `0.3`. Measure your own data: run a few sample queries with a low threshold, inspect where irrelevant posts begin, and pass a cutoff above that point:

```go
posts, err := search.Query[models.Post](q).
	Semantic().
	MinSimilarity(0.45).
	Paginate(r, r.Page(15))
```

On Meilisearch and Turbopuffer, a semantic search evaluates at most the first 1,000 matches, so pages past them are empty.

Filters, `With`, `Limit`, and all terminal methods work as they do in a text search. Because similarity determines the order, calling `OrderBy`, `OrderByDesc`, `Latest`, or `Oldest` on a semantic search returns an error naming the conflict. A semantic search still requires terms, so handle an empty search box before calling `search.Query`, as [empty searches](#empty-searches) describes.

<a name="hybrid-search"></a>
### Hybrid search

A semantic search can miss a post that contains an exact keyword or product code, while a text search misses posts that express the same idea in different words. Calling `Hybrid` combines both: Laravel takes the first 1,000 text matches and the first 1,000 semantic matches and merges their rankings so posts that score well in both appear first:

```go
posts, err := search.Query[models.Post](q).
	Hybrid().
	Paginate(r, r.Page(15))
```

Text and semantic rankings carry equal weight by default. If meaning should weigh more heavily, such as in a help center where readers rarely guess your exact terminology, call `Weights` with the text weight followed by the semantic weight:

```go
posts, err := search.Query[models.Post](q).
	Hybrid().
	Weights(1, 2).
	Paginate(r, r.Page(15))
```

`MinSimilarity` sets the minimum similarity for the semantic half of a hybrid search, so a post that matches neither the reader's words nor their meaning never appears. A hybrid search returns at most 1,000 results, so pages beyond them are empty.

On every engine, Laravel fuses the two rankings by each post's position, so `Weights` means the same thing everywhere. Because each engine ranks text matches differently, as [how each engine matches](#how-each-engine-matches) describes, hybrid ordering can also vary across engines.

<a name="letting-the-engine-embed"></a>
### Letting the engine embed

If you prefer not to call an embedding provider from your application, Meilisearch, Typesense, and Turbopuffer can generate embeddings for your documents and search terms themselves. Leave out the embedding field and `SearchEmbedder`, and configure the engine's embedding variable instead. `Semantic` and `Hybrid` then work as usual.

On **Typesense**, set `TYPESENSE_EMBEDDING_MODEL` to a model Typesense supports, such as its built-in `ts/all-MiniLM-L12-v2`, then run `laravel search:index`. The command adds an `embedding` field that Typesense computes from your model's text fields:

```ini
TYPESENSE_EMBEDDING_MODEL=ts/all-MiniLM-L12-v2
```

On **Turbopuffer**, set `TURBOPUFFER_EMBEDDING_MODEL` to one of [Turbopuffer's embedding models](https://turbopuffer.com/docs/embedding) available in your region. Laravel writes each post's text fields, joined with blank lines, to an `embedding_input` attribute that Turbopuffer embeds. Because Turbopuffer bills per embedded token, run `laravel search:import` once to embed existing rows rather than on every deploy:

```ini
TURBOPUFFER_EMBEDDING_MODEL=nvidia/nemotron-3-embed-8b
```

On **Meilisearch**, set `MEILISEARCH_EMBEDDING_SOURCE` to `huggingFace` for a Hugging Face model that Meilisearch downloads and runs itself, and `MEILISEARCH_EMBEDDING_MODEL` to the model's name. Then run `laravel search:index`, which adds an embedder named `laravel` to the index's settings:

```ini
MEILISEARCH_EMBEDDING_SOURCE=huggingFace
MEILISEARCH_EMBEDDING_MODEL=BAAI/bge-small-en-v1.5
```

To embed with OpenAI instead, set the source to `openAi`, and give Meilisearch your OpenAI API key:

```ini
MEILISEARCH_EMBEDDING_SOURCE=openAi
MEILISEARCH_EMBEDDING_MODEL=text-embedding-3-small
MEILISEARCH_EMBEDDING_API_KEY=sk-your-key
```

The embedder embeds each post's text fields, joined with blank lines. Meilisearch embeds only the first 400 bytes of that text, so a long body counts only as far as its opening. `search:index` changes the embedder only when the source, the model, or your text fields change. Meilisearch hides the API key it keeps, so after you change only `MEILISEARCH_EMBEDDING_API_KEY`, `search:index` leaves the old key in place, and you'll update it in Meilisearch yourself. If you later unset `MEILISEARCH_EMBEDDING_SOURCE`, the next `search:index` removes the `laravel` embedder from each index.

If you'd rather set up an embedder yourself, such as one with a `documentTemplate` of your own as [Meilisearch's AI-powered search guide](https://www.meilisearch.com/docs/capabilities/hybrid_search/getting_started) describes, set `MEILISEARCH_EMBEDDER` to its name instead, and `search:index` leaves it as it is. `laravel.New` returns an error when both `MEILISEARCH_EMBEDDER` and `MEILISEARCH_EMBEDDING_SOURCE` are set:

```ini
MEILISEARCH_EMBEDDER=posts
```

When a model has an [embedding field](#embedding-your-models) and the engine's embedding variable is also set, Laravel uses the model's embedding field. That lets one model embed with your `SearchEmbedder` while the engine embeds the others. Running a semantic search on a model that has neither an embedding field nor the engine's embedding variable returns an error naming both ways to configure embeddings.

<a name="keeping-the-index-in-sync"></a>
## Keeping the index in sync

Dedicated search engines store a copy of each searchable row, so Laravel keeps that copy up to date automatically. Whenever your application calls `model.Create`, `model.Update`, `model.Save`, or `model.Delete` on a searchable model, Laravel syncs the row after the write's [database transaction](database.md#transactions) commits. If a transaction rolls back, nothing syncs.

Typesense and Turbopuffer reflect a synced write as soon as it returns. Meilisearch applies writes asynchronously in the background, so a new or updated post may take a moment to appear in search results after `model.Create` or `model.Update` returns.

Each sync re-reads the row through [`SearchIndexed`](#choosing-which-rows-are-searchable). If `SearchIndexed` still returns the row, Laravel sends its tagged fields to the index. If it doesn't, such as when a post is unpublished or deleted, Laravel removes the row from the index.

A model with only search tags syncs on an update only when a tagged field changed, so calling `model.Increment(r, &post, "views", 1)` on every page view skips syncing. A model that defines `SearchIndexed`, `SearchDocument`, or `SearchEmbeddingInput` syncs on every update, because an update to any column could change whether the row belongs in the index or what it contains. To name the columns that trigger a sync instead, define `SearchNeedsReindex`:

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

If the search engine fails during a sync, such as when the search service is unreachable, the database write still succeeds because the row is already saved and retrying the request could save it twice. `model.Create` and the other model writes return `nil`, inside or outside `db.Transaction`, and Laravel reports the sync error to your application's error reporter. Once the service recovers, call `search.Sync` or run [`search:import`](#importing-and-flushing) to send missed rows. Because you call `search.Sync` directly, it returns sync errors to the caller.

The `database` engine queries your tables directly and has no separate index to sync, except for embedding models with an [embedding field](#embedding-your-models). Sync rules still apply when using the [search fake](#testing), which maintains an in-memory index.

<a name="queueing-syncs"></a>
### Queueing syncs

By default, Laravel syncs the index during the request that writes the model. In production, set `SEARCH_QUEUE=true` so syncs run on your [queue](queues.md) and a slow search service never delays web requests:

```ini
SEARCH_QUEUE=true
```

A queued sync carries the model's key and re-reads the row when a worker runs it, so the index receives the latest saved version. When an editor autosaves a post several times in a few seconds, Laravel [debounces](queues.md#debounced-jobs) each row's sync for 5 seconds while still running after at most 1 minute if edits keep arriving. When the search service fails, such as during a brief outage, a queued sync waits 1 second, then 5 seconds, then 30 seconds between each later attempt. A row's sync keeps retrying for 10 minutes, and a bulk sync's job tries 10 times. Laravel logs each failed attempt as a warning and reports the failure to your application's error reporter only when the sync runs out of tries, so one outage is reported once for each sync rather than once for each attempt. The sync then fails like any other queued job, and the report tells you to run `search:import` once the service answers.

Each single-row sync also acquires a lock on that row in your default [cache](cache.md) store so an older, slower sync can't overwrite a newer one. If a queued sync finds the row locked, it releases back onto the queue and retries for up to 10 minutes. Because both debouncing and row locks live in your cache, use a shared cache store such as `database` or `redis` in production.

To adjust the debounce windows, set `cfg.Search.DebounceFor` and `cfg.Search.MaxWait` inside your `Configure` function in `bootstrap/app.go`:

```go
// bootstrap/app.go
func configure(cfg *config.Config, env *config.Env) {
	cfg.Search.DebounceFor = 10 * time.Second
	cfg.Search.MaxWait = 2 * time.Minute
}
```

<a name="writes-that-skip-model-events"></a>
### Writes that skip model events

Bulk query operations such as `db.Table("posts").Update` or `Insert` don't dispatch [model events](models.md#events), so Laravel doesn't sync them automatically. After running a bulk write, pass a model, a slice of models, or a model query to `search.Sync`:

```go
_, err := db.Table("posts").
	Where("user_id", "=", user.ID).
	Update(r, db.Values{"published": false})
if err != nil {
	return web.Fail(err)
}

err = search.Sync(r, model.Query[models.Post]().WhereEq("user_id", user.ID))
```

`search.Sync` reads the rows in chunks of 500, sends the rows that `SearchIndexed` returns, and removes the others from the index. When `SEARCH_QUEUE=true`, a slice or query dispatches one job per 500 rows without debouncing.

A query finds only rows that still exist, so after a bulk delete, `search.Sync` can't find the deleted posts to remove them. Read their keys before deleting them, then pass the keys to `search.SyncKeys`, which removes the keys whose rows are gone:

```go
posts := model.Query[models.Post]().WhereEq("user_id", user.ID)

ids, err := posts.Pluck[int64](r, "id")
if err != nil {
	return web.Fail(err)
}

if _, err := posts.Delete(r); err != nil {
	return web.Fail(err)
}

err = search.SyncKeys[models.Post](r, ids)
```

<a name="pausing-syncing"></a>
### Pausing syncing

When you need to write many rows without syncing each one individually, such as inside a seeder that imports the whole table afterward, pass a context wrapped with `search.Muted`:

```go
ctx = search.Muted(ctx)

for _, post := range posts {
	if err := model.Create(ctx, &post); err != nil {
		return err
	}
}
```

Other model event listeners continue to receive the writes' events, and calling `search.Sync` explicitly still syncs a muted context's rows. To skip every event listener including syncing, use `event.Muted`.

<a name="importing-and-flushing"></a>
### Importing and flushing

When you make an existing model searchable, or change its tags, run `search:import` with the model's name, such as `Post` or `models.Post`, to send every row that `SearchIndexed` returns in chunks of 500. When `SEARCH_QUEUE=true`, Laravel queues one job per 500 rows instead. Pass `--fresh` to clear the index first and, for a model with an [embedding field](#embedding-your-models), embed every row again:

```shell
laravel search:import Post
laravel search:import Post --fresh
```

To remove every document from a model's index without re-importing, run `search:flush`:

```shell
laravel search:flush Post
```

Meilisearch flushes an index by deleting all of its documents, while Typesense and Turbopuffer delete the collection or namespace, which the next write or `search:index` recreates. When the index doesn't exist, `search:flush` says there's nothing to flush. On the `database` and `discard` engines, `search:import` and `search:flush` report that there's nothing to do.

For a model with an [embedding field](#embedding-your-models), `search:import` embeds only rows whose embedding column is `NULL` and sends existing stored embeddings for all other rows without re-embedding them. On the `database` engine, `search:import` reads only the rows missing an embedding and embeds them. After you switch embedding models, or when a failed sync left some rows with stale embeddings, pass `--fresh` to embed every row again, on every engine. Embedding every row calls your embedding provider once per 100 rows, so expect it to take a while on a large table.

Each command acts only on the single index you name, so it never modifies another application's indexes on a shared search service.

<a name="custom-engines"></a>
## Custom engines

If you want to use a search service that Laravel doesn't ship with, such as Algolia, implement `search.Engine`. An engine stores documents and answers searches with matching keys. Laravel converts each query into a `search.Request`, validates filters and sorts against your tags, and loads the models for the keys the engine returns, so an engine never sees a model or a database query:

```go
type Engine interface {
	Upsert(ctx context.Context, index *search.Index, documents []search.Document) error
	Delete(ctx context.Context, index *search.Index, keys []any) error
	Search(ctx context.Context, index *search.Index, request search.Request) (search.Hits, error)
	Flush(ctx context.Context, index *search.Index) (existed bool, err error)
	SyncIndex(ctx context.Context, index *search.Index) (search.Synced, error)
	DeleteIndex(ctx context.Context, name string) (existed bool, err error)
}
```

The `search.Index` describes the model's tagged fields so your engine can derive its settings from them. `SyncIndex` returns `search.IndexCreated`, `search.IndexUpdated`, or `search.IndexUpToDate` so `search:index` prints the right message, and returns `search.RebuildError` for a change the service can't make to an existing index. `Flush` and `DeleteIndex` report whether the index existed so `search:flush` and `search:delete-index` can tell a missing index from one they emptied or deleted. Register your engine by name in `SearchEngines` inside `bootstrap/app.go`, then select it with `SEARCH_ENGINE=algolia`:

```go
// bootstrap/app.go
SearchEngines: map[string]search.Engine{"algolia": algolia.New()},
```

A package registers an engine with `r.SearchEngine("algolia", algolia.New())` inside its `Register` function instead. An engine in `SearchEngines` overrides a package's engine of the same name. If `SEARCH_ENGINE` names an engine that no code registered, `laravel.New` returns an error listing the available engines.

Your engine doesn't need to search keys. When the key is tagged `text` and the query is a row's key, Laravel finds that row itself and asks your engine for the other matches with a filter that leaves the row out.

<a name="testing"></a>
## Testing

We recommend running your tests on the `database` engine. It searches your test database, so a test can create posts and search for them without a search service. New applications' `tests/tests.go` sets `SEARCH_ENGINE` to `database` for every test, so your tests never sync to the search service your `.env` file names for development:

```go
// tests/tests.go
laraveltest.Env(map[string]string{
	// ...
	"SEARCH_ENGINE": "database",
	// ...
}),
```

In this example, a test creates two posts and searches for the published one:

```go
// tests/feature/search_test.go
package feature_test

import (
	"testing"

	"go.laravel.com/search"

	"app/database/factories"
	"app/models"
	"app/tests"
)

func TestSearchesFindOnlyPublishedPosts(t *testing.T) {
	client := tests.New(t)
	client.Create(factories.Post, func(p *models.Post) {
		p.Title, p.Published = "Carbonara at home", true
	})
	client.Create(factories.Post, func(p *models.Post) {
		p.Title, p.Published = "Draft about carbonara", false
	})

	posts, err := search.Query[models.Post]("carbonara").WhereEq("published", true).Get(client.Context())
	if err != nil || len(posts) != 1 || posts[0].Title != "Carbonara at home" {
		t.Errorf("found %v, %v, want only the published post", posts, err)
	}
}
```

If most of your tests don't care about search, you may set `SEARCH_ENGINE` to `discard` in `tests/tests.go` instead. The `discard` engine keeps nothing and finds nothing, and Laravel embeds nothing on it, so creating a model with an [embedding field](#embedding-your-models) doesn't call your embedder. A test that searches then sets the `database` engine again with `laraveltest.Env(map[string]string{"SEARCH_ENGINE": "database"})`.

Your production engine may match words differently than the `database` engine, as [how each engine matches](#how-each-engine-matches) describes. To check searches against the real engine, put those tests in a file with a build tag such as `integration`, and pass `laraveltest.Env` to `tests.New` to override the engine that `tests/tests.go` sets. In this example, the test syncs posts to Typesense, whose host and API key come from the environment your tests run in. Give these tests their own `SEARCH_PREFIX` that includes your application's name, such as `test_blog_`. The prefix names the test's index `test_blog_posts`, so `search:flush` empties that index and never your development index or another application's indexes on a shared account:

```go
//go:build integration

// tests/feature/search_integration_test.go
package feature_test

import (
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/search"

	"app/database/factories"
	"app/models"
	"app/tests"
)

func TestTypesenseToleratesTypos(t *testing.T) {
	client := tests.New(t, laraveltest.Env(map[string]string{
		"SEARCH_ENGINE": "typesense",
		"SEARCH_PREFIX": "test_blog_",
	}))
	client.Command("search:flush Post").AssertSuccessful()
	client.Command("search:index Post").AssertSuccessful()
	client.Create(factories.Post, func(p *models.Post) { p.Title = "Carbonara at home" })

	posts, err := search.Query[models.Post]("carbonra").Get(client.Context())
	if err != nil || len(posts) != 1 {
		t.Errorf("found %v, %v, want the carbonara post", posts, err)
	}
}
```

Run the tests tagged `integration` with `-tags`. A plain `go test ./...` leaves out files with a build tag, so your everyday test runs don't need a search service:

```shell
go test -tags integration ./...
```

Typesense indexes a post before `client.Create` returns, but Meilisearch indexes it in the background, so a search that runs right away may not find it yet. On Meilisearch, retry the search for a few seconds before failing the test:

```go
var posts []models.Post
var err error
for range 50 {
	posts, err = search.Query[models.Post]("carbonra").Get(client.Context())
	if err != nil || len(posts) > 0 {
		break
	}
	time.Sleep(100 * time.Millisecond)
}
```

A semantic search calls your `SearchEmbedder` to embed the reader's terms, so put semantic searches in the integration group too.

To check what your application sends to an index, without a search service, install the in-memory fake with `searchtest.New` from the `go.laravel.com/searchtest` package. While it's installed, model writes sync to the fake, and searches match the terms anywhere in each text field:

```go
// tests/feature/publish_test.go
package feature_test

import (
	"fmt"
	"testing"

	"go.laravel.com/searchtest"

	"app/database/factories"
	"app/models"
	"app/tests"
)

func TestPublishingAPostIndexesIt(t *testing.T) {
	client := tests.New(t)
	index := searchtest.New(client)
	post := client.Create(factories.Post, func(p *models.Post) { p.Published = false })

	client.Post(fmt.Sprintf("/posts/%d/publish", post.ID), nil).AssertRedirect("/posts")

	index.AssertIndexed(post)
}
```

The fake also has `AssertNotIndexed(post)`, `AssertNothingIndexed[models.Post]()`, and `Documents[models.Post]()`, which returns the documents in the index.

> [!NOTE]
> On MySQL and MariaDB, a full-text search can't see rows written inside an uncommitted transaction, and refreshed tests never commit. To test `fulltext` search on MySQL or MariaDB, use `searchtest.New` or insert the rows in a seeder with [`laraveltest.SeedOnce`](testing.md#seeding-the-database), whose rows are committed.
