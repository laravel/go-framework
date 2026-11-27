# Search

- [Introduction](#introduction)
- [Configuration](#configuration)
- [Making a model searchable](#making-a-model-searchable)
    - [Search tags](#search-tags)
    - [Naming the index](#naming-the-index)
- [Searching](#searching)
    - [Filters and ordering](#filters-and-ordering)
    - [Loading relationships](#loading-relationships)
- [Choosing what the index holds](#choosing-what-the-index-holds)
- [Keeping the index in sync](#keeping-the-index-in-sync)
    - [Queued syncing](#queued-syncing)
    - [Writing without syncing](#writing-without-syncing)
    - [Importing and flushing](#importing-and-flushing)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Most applications grow a search box sooner or later: a blog lets readers find posts, and a help desk lets agents find tickets. The `search` package adds full-text search to your models. You tag the fields a search should match, and `search.Query` returns the matching models, best match first, as ordinary models and paginators.

For example, a blog might tag its posts' titles and bodies, then search them from a handler with the terms the reader typed:

```go
posts, err := search.Query[models.Post](r.Query("q")).WhereEq("published", true).Paginate(r, r.Page(15))
```

Laravel searches with the `database` engine by default, which runs each search as a query on the model's own table, so search needs no other service. It matches text with `like` on every database, and uses the database's full-text index for long text on PostgreSQL, MySQL, and MariaDB.

<a name="configuration"></a>
## Configuration

Search needs no configuration beyond listing each searchable model. List a zero value of each one in `Searchable` in `bootstrap/options.go`:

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
| `text` | Text that a search matches anywhere, such as a title | `like '%terms%'`, ignoring case |
| `prefix` | Text that a search matches from its start, such as an email address or a slug | `like 'terms%'`, which can use an ordinary index |
| `fulltext` | Long text with a full-text index, such as a post's body | The database's full-text search, ranked by relevance |
| `weight=N` | Text whose matches rank above matches in lighter fields | Nothing, since `like` doesn't rank |
| `filter` | A value that searches filter by | Any condition on the column |
| `sort` | A value that searches sort by | `order by` the column |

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

An engine that keeps its own index needs each write to reach it. Laravel syncs a searchable model after each `model.Create`, `model.Update`, `model.Save`, and `model.Delete`, once the write's transaction commits. A sync reads the model's row through `SearchIndexed`, so it sends the row when the query returns it, and removes the model from the index when the row is gone or the query leaves it out. The database engine reads your tables when each search runs, so it has no index to sync, and syncing does nothing.

Writes through a query, such as `db.Table("posts").Update` or `Insert`, don't dispatch model events, so sync their rows yourself with `search.Sync`. It takes a model, a slice of models, or a model query:

```go
_, err := db.Table("posts").Where("user_id", "=", user.ID).Update(r, db.Values{"published": false})
if err != nil {
	return web.Fail(err)
}

err = search.Sync(r, model.Query[models.Post]().WhereEq("user_id", user.ID))
```

`search.Sync` reads the rows again 500 at a time, so it also removes the rows a query deleted.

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

To remove every document from a model's index, run `search:flush`:

```shell
laravel search:flush Post
```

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
