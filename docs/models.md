# Database: Models

- [Introduction](#introduction)
- [Declaring models](#declaring-models)
    - [Table and column names](#table-and-column-names)
    - [Primary keys](#primary-keys)
    - [Defining fields](#defining-fields)
    - [Database defaults](#database-defaults)
    - [Timestamps](#timestamps)
    - [Enum columns](#enum-columns)
    - [JSON columns](#json-columns)
    - [Values over several columns](#values-over-several-columns)
- [Retrieving models](#retrieving-models)
    - [Filtering models](#filtering-models)
    - [Aggregates](#aggregates)
    - [Comparing with subqueries](#comparing-with-subqueries)
    - [Paginating results](#paginating-results)
    - [Scopes](#scopes)
    - [Chunking and streaming](#chunking-and-streaming)
    - [Ordering results](#ordering-results)
    - [Comparing models](#comparing-models)
- [Finding a model from a route](#finding-a-model-from-a-route)
    - [Customizing the key](#customizing-the-key)
    - [Nested models](#nested-models)
- [Creating models](#creating-models)
    - [Taking values from a form](#taking-values-from-a-form)
    - [Creating many models](#creating-many-models)
    - [Finding or creating models](#finding-or-creating-models)
    - [Upserts](#upserts)
    - [Replicating models](#replicating-models)
- [Updating models](#updating-models)
    - [Updating only the fields a request sends](#updating-only-the-fields-a-request-sends)
    - [Saving every column](#saving-every-column)
    - [Incrementing a column](#incrementing-a-column)
    - [Updating many rows](#updating-many-rows)
    - [Reloading from the database](#reloading-from-the-database)
- [Deleting models](#deleting-models)
- [Models in transactions](#models-in-transactions)
- [Serializing models](#serializing-models)
- [Hooks](#hooks)
- [Events](#events)
    - [Muting events](#muting-events)
    - [Which writes run hooks and events](#which-writes-run-hooks-and-events)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Nearly every page of your application reads or writes rows, such as the users who sign up and the posts they write. A model is a Go struct that represents one table. Each field is a column, and each value of the struct is one row. The `model` package reads rows into your structs and writes your structs back, so a query for posts returns a `[]Post`.

Before you start, [configure your database](database.md) and create the model's table in a [migration](migrations.md). Models live in your application's `models` package, one file per model. For example, here's a `Post` model for a blog:

```go
// models/post.go
package models

import "time"

type Post struct {
	ID          int64      `json:"id"`
	UserID      int64      `json:"user_id"`
	Title       string     `json:"title"`
	Body        *string    `json:"body"`
	Votes       int64      `json:"votes" db:",default"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}
```

A model needs nothing besides its fields. You don't embed a base type or write any methods. `Body` and `PublishedAt` are pointers because their columns may be NULL, which Go reads as `nil`. The `db:",default"` tag marks a column that has a default in the database, as the [database defaults](#database-defaults) section explains.

Once the model exists, your handlers may query it. Each function in the `model` package takes a context and runs on the database that the context carries. A handler's `*web.Request` is a context, so the handler passes `r`:

```go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Index(r *web.Request) *web.Response {
	posts, err := model.Query[models.Post]().
		WhereGt("votes", 100).
		WhereNotNull("published_at").
		Latest("published_at").
		Get(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(posts)
}
```

`Get` returns a `[]models.Post`. When no post matches, `Get` returns an empty slice, so the JSON response is `[]` rather than `null`.

<a name="declaring-models"></a>
## Declaring models

A model is a struct with an `ID` field and a field for each [column](#defining-fields). Each field's Go type decides how its column is read and written, and a nullable column's field is a pointer, which is `nil` for NULL.

A model encodes every field under its `json` tag when you return it as JSON. To control which fields appear in JSON and Inertia responses, check out [Serializing models](#serializing-models).

<a name="table-and-column-names"></a>
### Table and column names

Laravel names the table and the columns for you, so most models need no overrides:

| Convention | Rule | Override |
| --- | --- | --- |
| Table | The type's name in snake case, made plural: `Post` is `posts`, `BlogPost` is `blog_posts`, and `Category` is `categories` | A `TableName` method |
| Column | The field's name in snake case: `UserID` is `user_id`, `PublishedAt` is `published_at`, and `GitHubToken` is `git_hub_token` | A `db` tag, as in `db:"is_admin"` |
| Not a column | | `db:"-"`, or a `model` tag for a [relationship](model-relationships.md) |

A model whose table doesn't follow the convention, such as one that keeps people in `members`, has a `TableName` method:

```go
type Person struct {
	ID    int64  `json:"id"`
	Admin bool   `json:"admin" db:"is_admin"`
	Notes string `json:"-" db:"-"`
}

func (Person) TableName() string {
	return "members"
}
```

<a name="primary-keys"></a>
### Primary keys

A model's key is its `ID` field, which is usually an `int64` that the database assigns, such as from an auto-incrementing column. When you [create a model](#creating-models) with a zero ID, Laravel chooses how to assign the key from the field's type and `db` tag:

| Key field | New keys |
| --- | --- |
| `int64`, `int32`, and other integer types | Assigned by the database, such as from `table.ID()` |
| `uuid.UUID` | `Create`, `FirstOrCreate`, `InsertMany`, and `Upsert` generate a version 7 UUID when zero (tag `db:",default"` to let the database assign one instead) |
| `string` tagged `db:",uuid"` | Generates a version 7 UUID string when empty |
| `string` tagged `db:",ulid"` | Generates a 26-character ULID string when empty |
| Plain `string` or custom type | Must be set before creating the model |

If you set a `uuid.UUID`, `db:",uuid"`, or `db:",ulid"` key yourself before creating the model, Laravel keeps your value. A key type that implements `encoding.TextUnmarshaler` (such as `uuid.UUID`) lets [`model.FromRoute`](#finding-a-model-from-a-route) parse it from a route parameter.

<a name="defining-fields"></a>
### Defining fields

Each field of a model struct holds one column of its table. For example, an `Invoice` model might combine text, exact decimals, a calendar date, an IP address, and timestamps:

```go
// models/invoice.go
package models

import (
	"net/netip"
	"time"
	"uuid"

	"go.laravel.com/date"
	"go.laravel.com/numeric"
)

type Invoice struct {
	ID         uuid.UUID       `json:"id"`
	Number     string          `json:"number"`
	Subtotal   numeric.Decimal `json:"subtotal"`
	Paid       bool            `json:"paid" db:",default"`
	DueOn      *date.Date      `json:"due_on"`
	BilledFrom *netip.Addr     `json:"billed_from"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}
```

Laravel reads and writes the following field types, and a pointer to any of them for a nullable column:

| Go type | Import | Column kind |
| --- | --- | --- |
| `int64`, `int32`, and the other integer types | Built in | Integers |
| `float32`, `float64` | Built in | Floating-point numbers |
| `numeric.Decimal` | `go.laravel.com/numeric` | Exact [decimals](database.md#dates-times-and-decimals), such as money |
| `bool` | Built in | Booleans |
| `string`, or a string type of your own | Built in | Text, and [enums](#enum-columns) |
| `[]byte` | Built in | Binary |
| `time.Time` | `time` | Timestamps |
| `date.Date` | `go.laravel.com/date` | Calendar dates |
| `uuid.UUID` | `uuid` | [UUIDs](database.md#enums-uuids-and-ip-addresses) |
| `netip.Addr` | `net/netip` | [IP addresses](database.md#enums-uuids-and-ip-addresses) |
| `db.JSON[T]` | `go.laravel.com/db` | [JSON columns](#json-columns) |
| `db.Vector` | `go.laravel.com/db` | Vector embeddings, for [similarity search](queries.md#vector-similarity) |
| `crypt.Encrypted[T]` | `go.laravel.com/crypt` | [Encrypted columns](encryption.md#encrypting-model-columns) |

A field may also be [a type of your own](database.md#json-columns-and-types-of-your-own) with `Value` and `Scan` methods, which are the standard library's `driver.Valuer` and `sql.Scanner` interfaces.

When several models share columns, such as `CreatedAt` and `UpdatedAt`, you may declare those fields in a struct of their own and embed the struct in each model. The embedded struct's fields map to columns as if the model declared them.

<a name="database-defaults"></a>
### Database defaults

`model.Create` writes every column, including fields you left at their zero value, so a post created without a `Body` gets NULL. When a column has a default of its own in the database, such as an order's status that starts as `'draft'`, writing the zero value would replace the default with an empty string.

Tag those fields `db:",default"`. When a tagged field is zero, `model.Create` leaves the column out of the insert, so the database's default applies, and the created model holds the value that the database chose:

```go
type Order struct {
	ID        int64     `json:"id"`
	Status    string    `json:"status" db:",default"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
```

When you set the field, such as `Order{Status: "paid"}`, `model.Create` writes your value. The tag may follow a column name, as in `db:"state,default"`.

`model.Create` can't tell a zero value you chose from a field you left unset, so it never writes `false` or `""` to a field tagged `db:",default"`. When you need to write the zero value, such as an inactive account when the `active` column defaults to true, make the field a pointer. A nil `Active *bool` takes the default, and a pointer to `false` writes `false`.

<a name="timestamps"></a>
### Timestamps

When a model has `CreatedAt` and `UpdatedAt` fields, `model.Create` sets both, and every update sets `UpdatedAt`, so you don't need to set them yourself. The fields may be `time.Time` or `*time.Time`, to match the columns of [`table.Timestamps()`](schema.md#column-types). If you set a timestamp before you create the model, Laravel keeps your value, which is useful when you import rows that should keep their original times.

Model writes and the `Update`, `Increment`, and `Decrement` methods of a model query maintain `updated_at` too. Raw [`db.Table`](queries.md) queries don't set timestamps, so set them yourself when you need them.

<a name="enum-columns"></a>
### Enum columns

Many columns hold one of a few fixed values, such as a customer's plan. Declare a string type with a constant for each value, and give the model a field of that type. A string type reads and writes as the text it holds, so it needs no methods of its own:

```go
// models/customer.go
package models

type Plan string

const (
	Free Plan = "free"
	Pro  Plan = "pro"
)

type Customer struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
	Plan  Plan   `json:"plan"`
}
```

You compare and write the field with its constants, such as `WhereEq("plan", models.Pro)` and `db.Values{"plan": models.Pro}`. To store a value that carries data of its own, such as a plan with a seat count, use a [JSON column](#json-columns) instead.

<a name="json-columns"></a>
### JSON columns

Some columns hold structured data, such as a user's preferences. Declare a struct for the shape, and give the model a [`db.JSON`](database.md#json-columns-and-types-of-your-own) field of that struct. Back the column with `table.JSON` in your migration:

```go
// models/user.go
type Preferences struct {
	Theme         string `json:"theme"`
	Notifications bool   `json:"notifications"`
}

type User struct {
	ID          int64                `json:"id"`
	Name        string               `json:"name"`
	Preferences db.JSON[Preferences] `json:"preferences"`
}
```

`model.Create` writes the whole value as JSON, and reading the model decodes it into `user.Preferences.V`. To change one key without replacing the rest of the document, name the key after the column with `->` in [`model.Update`](#updating-models). The update sets the key in SQL, then reads the column back, so `user.Preferences.V.Theme` holds `dark` and `Notifications` keeps its value:

```go
err := model.Update(r, &user, db.Values{"preferences->theme": "dark"})
```

A query's `Update` writes the key on every matching row, and `Where` filters by a key in the same notation:

```go
_, err := model.Query[models.User]().Update(r, db.Values{"preferences->notifications": false})

dark, err := model.Query[models.User]().WhereEq("preferences->theme", "dark").Get(r)
```

To learn more about filtering by JSON, such as `WhereJSONContains` and `WhereJSONLength`, check out the query builder's section on [JSON columns](queries.md#json-columns).

<a name="values-over-several-columns"></a>
### Values over several columns

Sometimes you need to store one value in more than one column. For example, a price is an amount and a currency, and storing the two apart lets the database sum the amounts and index the currency. Declare a struct whose fields are those columns, and tag the model's field that holds it `db:",embed"`:

```go
// models/order.go
type Money struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

type Order struct {
	ID       int64 `json:"id"`
	Total    Money `json:"total" db:",embed"`
	Refunded Money `json:"refunded" db:"refund,embed"`
}
```

The columns take the field's column as a prefix, so `Total` reads and writes `total_amount` and `total_currency`, and `Refunded`, whose tag names the column `refund`, reads and writes `refund_amount` and `refund_currency`. To use the struct's columns without a prefix, embed it in the model as an anonymous field, as in `struct { ID int64; Money }`.

You write and compare a `Money` as one value. `model.Create` writes both of its columns, and an update names the value by the field's column, such as `refund`. A `Where` on `total` compares both columns with `=`. To filter, order, or pluck by one of the columns, name that column, such as `total_amount`:

```go
order := models.Order{Total: models.Money{Amount: 1500, Currency: "USD"}}
err := model.Create(r, &order)

err = model.Update(r, &order, db.Values{"refund": models.Money{Amount: 500, Currency: "USD"}})

paid, err := model.Query[models.Order]().WhereEq("total", order.Total).Get(r)
large, err := model.Query[models.Order]().WhereGt("total_amount", 1000).Get(r)
```

A model returned as JSON holds the value as an object, such as `"total": {"amount": 1500, "currency": "USD"}`. The `db:",embed"` tag works in [`db.Table`](queries.md) queries too, which scan rows into the same structs.

<a name="retrieving-models"></a>
## Retrieving models

Once you've declared a model and created its table, you may retrieve its rows. Start a query with `model.Query`, whose type argument is the model, and finish it with `Get`, which returns every row as a `[]models.Post`:

```go
posts, err := model.Query[models.Post]().Get(r)
```

To filter, order, or limit the rows, add clauses before `Get`. A model query takes the [query builder's](queries.md) clauses, such as `Where`, `WhereNotNull`, `Latest`, and `Limit`, and doesn't touch the database until you call a method like `Get`:

```go
posts, err := model.Query[models.Post]().
	WhereNotNull("published_at").
	Latest("published_at").
	Limit(10).
	Get(r)
```

To retrieve a single model by its ID, pass the ID to `model.Find`. When no row has the ID, `Find` returns a `*db.NotFoundError`, which responds with a 404. A handler passes that error to `web.Fail`, as it does every other error, and needs no check of its own:

```go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Show(r *web.Request) *web.Response {
	// Responds with a 404 if no post has this ID...
	post, err := model.Find[models.Post](r, r.PathValue("post"))
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}
```

When a model's ID comes from a route parameter like this, you'll usually let [`model.FromRoute`](#finding-a-model-from-a-route) find the model, which also responds with a 404 for a parameter that doesn't parse, such as `/posts/hello`. To handle a missing row yourself, such as in code that skips a post someone deleted, check `db.IsNotFound(err)`, which matches both `*db.NotFoundError` and `sql.ErrNoRows`.

To retrieve several models by their IDs in one query, such as the posts a user picked in a form, pass the IDs to `FindMany`. It returns the models it finds, in the query's order, and skips an ID with no row:

```go
posts, err := model.Query[models.Post]().OrderBy("title").FindMany(r, form.PostIDs)
```

To retrieve the first model that matches a query, call `First`. Like `Find`, `First` returns a `*db.NotFoundError` when no row matches. When the query should match exactly one row, such as a user's single active subscription, call `Sole` instead, which also returns a `*db.MultipleRowsError` when more than one row matches:

```go
post, err := model.Query[models.Post]().
	WhereGt("votes", 100).
	Latest("published_at").
	First(r)

post, err = model.Query[models.Post]().WhereEq("slug", slug).Sole(r)
```

When you already hold some models and need their IDs, such as to find the posts of a page of users, pass the models to `model.Keys`, which returns the IDs in order:

```go
users, err := model.Query[models.User]().OrderBy("name").Limit(10).Get(r)
if err != nil {
	return web.Fail(err)
}

posts, err := model.Query[models.Post]().WhereIn("user_id", model.Keys(users)).Get(r)
```

To retrieve one column's values without reading whole models, call `Pluck`, which returns a slice, or `Value`, which returns the first row's value. Both take the column's Go type as a type argument, because Go can't infer the type from the column's name:

```go
titles, err := model.Query[models.Post]().OrderBy("title").Pluck[string](r, "title")

title, err := model.Query[models.Post]().WhereEq("id", 1).Value[string](r, "title")
```

> [!NOTE]
> A model query reads every column, so its rows fill the whole struct. To include values computed from related rows, such as each post's number of comments, use [`WithCount` and the other relationship aggregates](model-relationships.md#counting-related-models). To read only some of the columns into another struct, start with [`db.Table`](queries.md#retrieving-rows) instead.

<a name="filtering-models"></a>
### Filtering models

Use the operator helpers (`WhereEq`, `WhereNe`, `WhereLt`, `WhereLe`, `WhereGt`, `WhereGe`) or `Where` with an explicit operator to keep the models matching a comparison. Each clause you add narrows the results further:

```go
posts, err := model.Query[models.Post]().
	WhereEq("user_id", user.ID).
	WhereGe("votes", 10).
	WhereNotNull("published_at").
	Get(r)
```

A model query has the query builder's other conditions too. Here are the ones you'll use most often:

| Method | Keeps the models whose column |
| --- | --- |
| `WhereEq`, `WhereNe`, `WhereLt`, `WhereLe`, `WhereGt`, `WhereGe` | Compares with `value` using `=`, `<>`, `<`, `<=`, `>`, or `>=` |
| `Where(column, operator, value)` | Compares true with `value`, using `=`, `<>`, `<`, `<=`, `>`, `>=`, `like`, or `not like` |
| `WhereIn(column, values)`, `WhereNotIn` | Is, or isn't, in a slice or a [subquery](#comparing-with-subqueries). An empty slice matches no models |
| `WhereBetween(column, low, high)` | Is between the two values |
| `WhereNull(column)`, `WhereNotNull` | Is, or isn't, NULL |
| `WhereLike(column, pattern, caseSensitive)` | Matches a `like` pattern, ignoring case or not on every database (`OrWhereLike`, `WhereNotLike`, and `OrWhereNotLike` are also available) |
| `WhereColumn(first, operator, second)` | Compares true with another column of the same row |
| `WherePast(column)`, `WhereFuture` | Is before, or after, the current time |
| `WhereToday(column)`, `WhereBeforeToday`, `WhereAfterToday` | Has a date that's today, before today, or after today, in UTC |

`OrWhere` (and `OrWhereEq`, `OrWhereNe`, `OrWhereLt`, `OrWhereLe`, `OrWhereGt`, `OrWhereGe`) joins a condition to the ones before it with `or`. To put conditions in parentheses, pass a function to `WhereGroup`. For example, this query keeps the published posts that are popular or that the current user wrote:

```go
posts, err := model.Query[models.Post]().
	WhereNotNull("published_at").
	WhereGroup(func(q *model.Builder[models.Post]) *model.Builder[models.Post] {
		return q.WhereGt("votes", 100).OrWhereEq("user_id", user.ID)
	}).
	Get(r)
```

A clause names its columns as strings, such as `"votes"`, so a typo would otherwise reach the database. A model query checks each column against the model's fields when you add the clause, and panics when the model has no such column:

```text
model: Post has no column "vots": its columns are id, user_id, title, body, votes, published_at, created_at, updated_at
```

A typo is a mistake in your code, so the first test that runs the query finds it. A column name from a request would panic too, so check a sort parameter against the columns you allow before you pass it to a clause.

To filter by another table, join the table and prefix its columns with the table's name. A column without a prefix belongs to the model:

```go
posts, err := model.Query[models.Post]().
	Join("users", "users.id", "=", "user_id").
	Where("users.active", "=", true).
	Get(r)
```

When you need a condition that the clauses don't have, write it in SQL with `WhereRaw`. The column check skips raw SQL:

```go
posts, err := model.Query[models.Post]().
	Where("votes", ">", 100).
	WhereRaw("extract(dow from created_at) = ?", 1).
	Get(r)
```

A model query is a value, like a `db.Table` query. Each clause returns a new query and leaves the one you call it on unchanged, so you may keep a query in a variable and build several queries from it.

<a name="aggregates"></a>
### Aggregates

Model queries have the same aggregate methods as [`db.Table` queries](queries.md#aggregates): `Count`, `CountDistinct`, `Exists`, `Sum`, `Avg`, `Min`, and `Max`. `Sum`, `Avg`, `Min`, and `Max` take the type of the value they return as a type argument:

```go
published, err := model.Query[models.Post]().WhereNotNull("published_at").Count(r)

hasDrafts, err := model.Query[models.Post]().WhereNull("published_at").Exists(r)

totalVotes, err := model.Query[models.Post]().Sum[int64](r, "votes")
averageVotes, err := model.Query[models.Post]().Avg[*float64](r, "votes")
topVotes, err := model.Query[models.Post]().Max[*int64](r, "votes")
```

`Sum` returns 0 when no post matches. The database returns NULL for an average, a smallest value, or a largest value of no rows, so if no post may match, ask for a pointer, as the example does, which is then `nil`.

<a name="comparing-with-subqueries"></a>
### Comparing with subqueries

Sometimes the value you want to compare with lives in another table or needs an aggregate across rows. For example, you might list the posts by users who are banned, or the posts with more votes than the site's average. Rather than loading those values first, call `Select` on a model query to read only the column you name, and pass that query to `WhereIn` or `Where` so the database runs it as a subquery:

```go
banned := model.Query[models.User]().Where("banned", "=", true).Select("id")

posts, err := model.Query[models.Post]().WhereIn("user_id", banned).Get(r)

average := db.Table("posts").SelectRaw("avg(votes)")

popular, err := model.Query[models.Post]().Where("votes", ">", average).Get(r)
```

The subquery runs inside the outer query as part of one statement, so the users never load into your application. `Select` checks its columns against the model's fields, as every other clause does. A comparison takes any query that reads one column, such as the `db.Table` query of an average here.

<a name="paginating-results"></a>
### Paginating results

When a page shows a long list of models, call `Paginate` in place of `Get` to read one page of them, along with the links and totals the page needs. `r.Page` reads the page number from the request:

```go
posts, err := model.Query[models.Post]().
	WhereNotNull("published_at").
	Latest("published_at").
	Paginate(r, r.Page(15))
```

You may also call `SimplePaginate` for previous and next links without counting every row, or `CursorPaginate` for large tables that a reader scrolls through. To learn more about rendering the links, infinite scroll, and customizing the page's URLs, check out the [pagination guide](pagination.md).

<a name="scopes"></a>
### Scopes

You'll often filter by the same conditions in many places, such as posts that are popular or published. A scope gives those conditions a name. Write it as a function that takes the query and returns it, next to the model, and apply it with `Scope`:

```go
// models/post.go
func Popular(q *model.Builder[Post]) *model.Builder[Post] {
	return q.Where("votes", ">", 100)
}

func Published(q *model.Builder[Post]) *model.Builder[Post] {
	return q.WhereNotNull("published_at")
}
```

```go
posts, err := model.Query[models.Post]().
	Scope(models.Popular).
	Scope(models.Published).
	Latest("published_at").
	Get(r)
```

A scope that takes arguments, such as the user whose posts you want, is a function that returns a scope:

```go
func By(userID int64) func(*model.Builder[Post]) *model.Builder[Post] {
	return func(q *model.Builder[Post]) *model.Builder[Post] {
		return q.Where("user_id", "=", userID)
	}
}
```

For a clause that depends on input, such as a search box, use `When`. It applies its function only when its condition is true:

```go
search := r.URL.Query().Get("search")

posts, err := model.Query[models.Post]().
	When(search != "", func(q *model.Builder[models.Post]) *model.Builder[models.Post] {
		return q.Where("title", "like", "%"+search+"%")
	}).
	Get(r)
```

<a name="chunking-and-streaming"></a>
### Chunking and streaming

Code that cleans up old posts or backfills a column may need to work through tens of thousands of rows, more than you want to hold in memory at once. Instead, read the rows in pages. `ChunkByID` reads the models in pages ordered by their ID, and each page starts after the last ID of the page before, so the loop may change or delete the rows it reads. For example, a function that a [command](console.md) calls takes the context as its first argument and passes the context to each query:

```go
func DeleteUnvotedPosts(ctx context.Context) error {
	unvoted := model.Query[models.Post]().Where("votes", "=", 0)

	for posts, err := range unvoted.ChunkByID(ctx, 100) {
		if err != nil {
			return err
		}
		for _, post := range posts {
			if err := model.Delete(ctx, &post); err != nil {
				return err
			}
		}
	}

	return nil
}
```

`LazyByID` reads the same pages and yields one model at a time, as in `for post, err := range unvoted.LazyByID(ctx, 100)`. `ChunkByIDDesc` and `LazyByIDDesc` walk the IDs from highest to lowest, so the newest rows come first.

`Chunk` reads pages in the query's own order, such as the most popular posts first. Each page skips as many posts as the pages before it held. If the loop deletes posts, or changes the columns that the query filters or orders by, later pages would skip some rows, so use `ChunkByID` for that work. `Chunk`, `ChunkByID`, and `LazyByID` load the query's [relationships](model-relationships.md#eager-loading) into every page.

`Cursor` runs one query and yields each model as the database returns it, so your application holds only one model at a time. `Cursor` loads no relationships, and the query stays open until the loop ends, so keep the loop's work short.

<a name="ordering-results"></a>
### Ordering results

A list page usually shows its rows in a set order, such as the most popular posts first. `OrderBy` sorts by a column, smallest first, and `OrderByDesc` sorts largest first. Each later order sorts the rows that the earlier ones leave tied:

```go
posts, err := model.Query[models.Post]().
	OrderByDesc("votes").
	OrderBy("title").
	Get(r)
```

To show the newest rows first, pass a timestamp column to `Latest`. `Oldest` sorts the other way:

```go
posts, err := model.Query[models.Post]().Latest("created_at").Limit(10).Get(r)
```

Sometimes the order depends on another table's rows, such as listing users by when they last logged in. Pass `OrderBySub` a [`db.Table` query](queries.md) that reads one value for each model, and compare the subquery's column with the model's table to tie the two together. `OrderBySubDesc` sorts largest first:

```go
lastLogin := db.Table("logins").
	SelectRaw("max(created_at)").
	WhereColumn("logins.user_id", "=", "users.id")

users, err := model.Query[models.User]().OrderBySubDesc(lastLogin).Get(r)
```

To sort by how many related models each model has, such as the users with the most posts, check out [ordering by a relationship count](model-relationships.md#filtering-by-the-number-of-related-models).

Sometimes you need to sort rows in an order of your own rather than alphabetically or numerically. For example, a support queue should show urgent tickets before high-priority tickets, even though `"urgent"` sorts after `"high"` alphabetically:

```go
// models/ticket.go
package models

import "time"

type Priority string

const (
	Low    Priority = "low"
	Medium Priority = "medium"
	High   Priority = "high"
	Urgent Priority = "urgent"
)

type Ticket struct {
	ID        int64     `json:"id"`
	Priority  Priority  `json:"priority"`
	CreatedAt time.Time `json:"created_at"`
}
```

Use `InOrderOf` to sort the rows by the position of their column's value in a list. Rows whose value isn't in the list come last:

```go
tickets, err := model.Query[models.Ticket]().
	InOrderOf("priority", models.Urgent, models.High).
	OrderBy("created_at").
	Get(r)
```

This query returns the urgent tickets first, then the high-priority tickets, and then the low and medium tickets together. Within each group, the oldest ticket comes first.

<a name="comparing-models"></a>
### Comparing models

Sometimes you hold two models and need to know whether they're the same row, such as whether a comment's author also wrote the post. `model.Is` takes two pointers to models. A loaded `belongs_to` or `has_one` [relationship](model-relationships.md) field is already a pointer, so you may pass the field directly:

```go
post, err := model.Query[models.Post]().With("user", "comments.user").Find(r, r.PathValue("post"))
if err != nil {
	return web.Fail(err)
}

for _, comment := range post.Comments {
	fromAuthor := model.Is(comment.User, post.User)
	// ...
}
```

`Is` compares the models' IDs and ignores their other fields, so a model you changed in memory still matches the row you read. `Is` returns false when either pointer is nil or either model has a zero ID. To check a model's values, as a test does, compare the structs with `==` or `cmp.Diff` instead.

<a name="finding-a-model-from-a-route"></a>
## Finding a model from a route

A route that shows or changes one model usually takes its key in the URL, such as `/posts/42`. `model.FromRoute` finds the model that the route parameter refers to:

```go
// routes/web.go
route.Get("/posts/{post}", posts.Show).Name("posts.show")
```

```go
func Show(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}
```

`FromRoute` parses the parameter to the type of the model's `ID` field. A key with no row responds with a 404, and so does a parameter that doesn't parse, such as `/posts/hello`.

When you already have the ID, such as a post's `UserID`, pass the ID to `model.Find`:

```go
author, err := model.Find[models.User](r, post.UserID)
```

<a name="customizing-the-key"></a>
### Customizing the key

A blog may link to its posts by slug, such as `/blog/hello-world`, rather than by ID. If every route should find posts by slug, give the model a `RouteKeyName` method that names the column. `FromRoute` then finds the post whose `slug` holds the parameter:

```go
// models/post.go
func (Post) RouteKeyName() string { return "slug" }
```

To link to the post, pass the post itself. The URL holds the column that `RouteKeyName` names, or the ID for a model without the method:

```go
return web.RedirectRoute("posts.show", "post", &post) // /posts/hello-world
```

Sometimes only one route finds the model by another column, such as a public blog page that finds posts by slug while the admin pages keep using the ID. Name the column after a colon in the route's path, and `model.FromRoute` finds the model by that column automatically:

```go
// routes/web.go
route.Get("/blog/{post:slug}", posts.Show).Name("blog.show")
```

You may also pass the column directly to `model.FromRouteBy`, which parses the parameter to the type of that column's field:

```go
post, err := model.FromRouteBy[models.Post](r, "post", "slug")
```

Some routes should only find some of the posts, such as a public page that shows only published posts. A query has `FromRoute` and `FromRouteBy` methods too, so the query's clauses apply, and a draft responds with a 404:

```go
post, err := model.Query[models.Post]().Scope(models.Published).FromRoute(r, "post")
```

<a name="nested-models"></a>
### Nested models

In a nested route such as `/users/{user}/posts/{post}`, find the post through the user's [relationship](model-relationships.md#querying-related-models). A request for another user's post then gets a 404, as a missing post does, so your application never shows one user's post under another user's URL, and two users may each own a post with the slug `hello-world`:

```go
func Show(r *web.Request) *web.Response {
	user, err := model.FromRoute[models.User](r, "user")
	if err != nil {
		return web.Fail(err)
	}

	post, err := model.Related[models.Post](&user, "posts").FromRoute(r, "post")
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}
```

Through a `belongs_to_many` relationship, such as `/teams/{team}/members/{user}`, the same call finds only the team's own members.

<a name="creating-models"></a>
## Creating models

Besides reading rows, your application adds new ones, such as a post that a user wrote. `model.Create` inserts a model and sets its fields to the row that the database stored. Afterward, the model holds its new ID, its [timestamps](#timestamps), and the [database's defaults](#database-defaults):

```go
post := models.Post{Title: "My first post"}
if err := model.Create(r, &post); err != nil {
	return web.Fail(err)
}

return web.RedirectRoute("posts.show", "post", post.ID)
```

When a write breaks a unique index, such as a second user with an email address that's taken, `db.IsUniqueViolation(err)` returns true for the error. Check it when you'd rather tell the user what went wrong than fail the request.

<a name="taking-values-from-a-form"></a>
### Taking values from a form

Most creates take their values from a form, and a request can send fields that your form never showed. If your application wrote every field a request sent, a request could add `votes=1000` or make its user an administrator. Instead, the struct literal you write decides which columns a request may set. [Validate](validation.md) the input into a form struct of its own, then copy the fields you allow into the model:

```go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type StorePost struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (f *StorePost) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Title, rule.Required, rule.Max(255)),
		rule.Field(&f.Body, rule.Required),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[StorePost]()
	if err != nil {
		return web.Fail(err)
	}

	post := models.Post{Title: form.Title, Body: &form.Body}
	if err := model.Create(r, &post); err != nil {
		return web.Fail(err)
	}

	return web.RedirectRoute("posts.show", "post", post.ID)
}
```

Whatever the request sends, it can't set a column that the handler doesn't copy, such as `votes`. Don't validate input into the model struct itself, because then the request may set every field of the model.

<a name="creating-many-models"></a>
### Creating many models

Sometimes one action creates several rows, such as an import that adds a few posts at once. `model.CreateMany` creates each model in a slice as `model.Create` does, all in one transaction. If any insert fails, none of the rows stay, and the slice keeps the values it had before the call:

```go
posts := []models.Post{
	{Title: "Release notes", UserID: user.ID},
	{Title: "Upgrade guide", UserID: user.ID},
}
if err := model.CreateMany(r, posts); err != nil {
	return web.Fail(err)
}

// posts[0].ID and posts[1].ID hold the new IDs.
```

For thousands of rows, such as in a seeder, `model.InsertMany` is faster, because it writes the rows with multi-row inserts. `InsertMany` doesn't read the rows back, so the models keep a zero ID. It also runs no [hooks](#hooks) and dispatches no [events](#events).

To learn more about creating a model through a relationship, such as a comment on a post, check out the model relationships guide's section on [creating related models](model-relationships.md#creating-related-models).

<a name="finding-or-creating-models"></a>
### Finding or creating models

Sometimes you want a row that may already exist, such as the tag a user types into a post's form. Here's a `Tag` model, whose `slug` column has a unique index:

```go
// models/tag.go
type Tag struct {
	ID        int64     `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
```

`model.FirstOrCreate` takes two sets of values. It returns the first model whose columns equal the first set, and when no row matches, it creates a model from both sets. In this handler, a `StoreTag` form struct holds the tag's name, such as `Go Tips`, and its slug, such as `go-tips`:

```go
package tags

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[StoreTag]()
	if err != nil {
		return web.Fail(err)
	}

	tag, _, err := model.FirstOrCreate[models.Tag](r,
		db.Values{"slug": form.Slug},
		db.Values{"name": form.Name},
	)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(tag)
}
```

The slug finds an existing tag, and a new tag gets both the slug and the name. When a new row needs no values beyond the ones that find it, pass `nil` as the second set.

`model.UpdateOrCreate` takes the same arguments. When it finds the row, `UpdateOrCreate` writes the second set of values to the row, as [`model.Update`](#updating-models) does, instead of returning the row unchanged:

```go
tag, _, err := model.UpdateOrCreate[models.Tag](r,
	db.Values{"slug": form.Slug},
	db.Values{"name": form.Name},
)
```

Both functions also return whether they created the model. For example, a sign-in with a social account might find the user by email, and send a welcome email only to a user it just created:

```go
user, created, err := model.FirstOrCreate[models.User](r,
	db.Values{"email": profile.Email},
	db.Values{"name": profile.Name},
)
if err != nil {
	return web.Fail(err)
}

if created {
	// Queue the welcome email to user.Email...
}
```

Give the columns that find the row a unique index, such as on `slug`. When two requests add the same tag at once, the index makes the second insert fail, and the second call returns the tag that the first call created. Without the index, you get two tags.

<a name="upserts"></a>
### Upserts

When you import a batch of rows, such as products from a supplier's feed in a nightly command, some of the products may already exist. `model.Upsert` inserts the models in one statement and updates the rows that already exist. For example, here's a `Product` model whose `sku` column has a unique index:

```go
// models/product.go
type Product struct {
	ID        int64     `json:"id"`
	SKU       string    `json:"sku"`
	Name      string    `json:"name"`
	Price     int64     `json:"price"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
```

An import command's function passes `Upsert` the products, the columns that identify an existing row, and the columns to update:

```go
func ImportProducts(ctx context.Context) error {
	products := []models.Product{
		{SKU: "TSHIRT-M", Name: "T-shirt, medium", Price: 2500},
		{SKU: "TSHIRT-L", Name: "T-shirt, large", Price: 2500},
	}

	_, err := model.Upsert(ctx, products, []string{"sku"}, "name", "price")

	return err
}
```

`Upsert` inserts a product with a new SKU. For a SKU that exists, `Upsert` updates `name`, `price`, and `updated_at`, and keeps the rest of the row. The identifying columns need a unique index, such as on `sku`. When you pass no update columns, `Upsert` updates every column except the ID, `created_at`, and the identifying columns.

`Upsert` writes the rows without reading them back, so the models you pass keep a zero ID.

<a name="replicating-models"></a>
### Replicating models

Sometimes a new row shares most of its columns with a row you already have, such as a billing address that matches the shipping address. `model.Replicate` returns a copy of a model whose ID and timestamps are zero. Change the fields that differ, then create the copy:

```go
billing := model.Replicate(shipping)
billing.Kind = "billing"

if err := model.Create(r, &billing); err != nil {
	return web.Fail(err)
}
```

The copy gets its own ID and timestamps when you create it. The copy holds none of the relationships or counts that `shipping` loaded, because a relationship such as the address's orders belongs to the original row.

To leave a column out of the copy, such as delivery instructions that only apply to shipping, set its field to the zero value. The new row then gets NULL, or the column's default for a field tagged `db:",default"`:

```go
billing := model.Replicate(shipping)
billing.Kind = "billing"
billing.Instructions = nil
```

<a name="updating-models"></a>
## Updating models

When a user edits their post, your application only needs to write the columns they changed. `model.Update` writes the columns you name, along with `updated_at`, then sets those fields on the model to the values that the database stored. For example, this handler finds the post from the route and changes its title from an `UpdatePost` form struct, which validates the input as `StorePost` does:

```go
package posts

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Update(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	form, err := r.Validate[UpdatePost]()
	if err != nil {
		return web.Fail(err)
	}

	if err := model.Update(r, &post, db.Values{"title": form.Title}); err != nil {
		return web.Fail(err)
	}

	return web.RedirectRoute("posts.show", "post", post.ID)
}
```

`Update` compares each value with the model's field and writes only the columns whose values differ. When the author saves the form without changing the title, `Update` runs no query, no [`Updating` hook](#hooks), and no [`Updated` event](#events), and `updated_at` keeps its value. The model's other fields keep their current values, including changes you made to the struct and didn't write. When the row is gone, `Update` returns a `*db.NotFoundError`.

To update many rows in a single query, check out [Updating many rows](#updating-many-rows).

<a name="updating-only-the-fields-a-request-sends"></a>
### Updating only the fields a request sends

An HTML form sends every field, so an update from a form may write each of its fields. A JSON `PATCH` request, or an Inertia form that sends only the fields the user changed, leaves out the fields the user didn't touch. Writing a pointer field for each of those would clear the columns the request left out.

To tell a field the request left out from one it sent as `null`, declare the field as a [`validation.Sometimes`](validation.md#fields-a-request-may-leave-out) and pass it straight into `db.Values`. Laravel unwraps each present field and omits any field the request left out. For example, assuming `users` has a nullable `bio` column:

```go
package profile

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type EditProfile struct {
	Name validation.Sometimes[string]  `json:"name"`
	Bio  validation.Sometimes[*string] `json:"bio"`
}

func (f *EditProfile) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(255)),
		rule.Field(&f.Bio, rule.Max(1000)),
	)
}

func Update(r *web.Request) *web.Response {
	form, err := r.Validate[EditProfile]()
	if err != nil {
		return web.Fail(err)
	}

	user := r.User[models.User]()
	if err := model.Update(r, user, db.Values{
		"name": form.Name,
		"bio":  form.Bio,
	}); err != nil {
		return web.Fail(err)
	}

	return web.Back()
}
```

With this form, sending `{"name": "Taylor"}` updates `name` without touching `bio`, whereas sending `{"bio": null}` clears `bio` without touching `name`. When the request sends neither field, `model.Update` runs no query. Passing `Sometimes` values directly in `db.Values` works across every update method, including `model.Query[T]().Update`, `model.UpdateJoinRow`, `model.AttachWith`, and `model.SyncWith`.

Validation skips any `Sometimes` field the request leaves out, so `rule.Required` on `name` means the value can't be empty when the request sends it. To learn more, check out the validation guide's section on [fields a request may leave out](validation.md#fields-a-request-may-leave-out).

<a name="saving-every-column"></a>
### Saving every column

When your code has changed several fields of a model, listing each column in `db.Values` would repeat every change. Instead, `model.Save` writes every column except the ID and `created_at`, sets `updated_at`, and reads the stored row back:

```go
published := date.Now(r)
post.Title = "Release notes"
post.PublishedAt = &published

err := model.Save(r, &post)
```

`Save` only updates rows. It returns an error for a model with a zero ID, so use `model.Create` for a new model.

<a name="incrementing-a-column"></a>
### Incrementing a column

A counter such as a post's votes goes up with every reader's vote, and two votes can arrive at the same time. `model.Increment` adds to the column in the database, as `votes = votes + 1`, so two requests that increment at once don't overwrite each other. The model then holds the count the database stored:

```go
err := model.Increment(r, &post, "votes", 1)
err = model.Decrement(r, &post, "votes", 1)
```

`Increment` and `Decrement` write `updated_at` too, and run [hooks](#hooks) and [events](#events) as `model.Update` does. They add whole numbers. For another change that SQL computes, such as raising a rating by 10%, set the column with `db.Raw`, as in `db.Values{"rating": db.Raw("rating * ?", 1.1)}`.

<a name="updating-many-rows"></a>
### Updating many rows

When you need to apply the same change to every row that matches a query, such as publishing all of a user's drafts, loading each post only to update it would run a query per post. Call `Update` on the query instead, which runs one `UPDATE` statement without loading the rows, sets `updated_at` unless you set it yourself, and returns how many rows it changed:

```go
package posts

import (
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func PublishDrafts(r *web.Request) *web.Response {
	user := r.User[models.User]()

	_, err := model.Query[models.Post]().
		WhereEq("user_id", user.ID).
		WhereNull("published_at").
		Update(r, db.Values{"published_at": date.Now(r)})
	if err != nil {
		return web.Fail(err)
	}

	return web.Back()
}
```

A query has `Increment` and `Decrement` methods too, which change the column of every matching row in the database:

```go
changed, err := model.Query[models.Post]().WhereNotNull("published_at").Increment(r, "votes", 1)
```

The query's `Update` checks its columns against the model's fields, as every clause does, and accepts [JSON keys](#json-columns) such as `"preferences->theme"` and `db.Raw` values. Because a query update never reads the rows as models, it runs no [hooks](#hooks) and dispatches no [events](#events). When listeners must hear about each changed row, load the models and update them one at a time.

An update on a query can't have joins, an order, or a limit, and returns an error if it does. To learn more, check out the query builder's section on [updates](queries.md#updates).

<a name="reloading-from-the-database"></a>
### Reloading from the database

When a query update or another request changes a row, the model you hold still has the old values. `model.Refresh` reads the model's row again and replaces the struct's fields with the stored values. It also reloads each relationship the model holds, so a post that holds its comments holds the comments the database has now:

```go
if err := model.Refresh(r, &post); err != nil {
	return web.Fail(err)
}
```

If you'd rather keep the model you hold and read the stored row beside it, such as to compare the two, use `model.Fresh`, which returns a new model without relationships. When the row is gone, both functions return a `*db.NotFoundError`:

```go
stored, err := model.Fresh(r, &post)
```

<a name="deleting-models"></a>
## Deleting models

When a user deletes a post they wrote, pass the post to `model.Delete`, which deletes the post's row. When the row is already gone, such as when two requests delete the same post, `Delete` returns a `*db.NotFoundError`:

```go
func Destroy(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	if err := model.Delete(r, &post); err != nil {
		return web.Fail(err)
	}

	return web.RedirectRoute("posts.index")
}
```

Sometimes you know the IDs of the posts to delete, such as the posts a user checks in a bulk action. Pass the IDs to `model.Destroy`. It reads each post and deletes it as `model.Delete` does, in one transaction, so each post runs its [`Deleting` hook](#hooks) and dispatches its [`Deleted` event](#events). It returns how many posts it deleted, and skips an ID with no row:

```go
deleted, err := model.Destroy[models.Post](r, form.PostIDs...)
```

To delete many rows without loading them, such as every draft, call `Delete` on a query. The query's `Delete` returns how many rows it deleted and, like a [query update](#updating-many-rows), runs no hooks and dispatches no events:

```go
deleted, err := model.Query[models.Post]().WhereNull("published_at").Delete(r)
```

<a name="models-in-transactions"></a>
## Models in transactions

Some actions write several rows that must all stay or all go, such as a reader's vote and the post's count of votes. Every function in the `model` package runs on the database that its context carries. Inside [`db.Transaction`](database.md#transactions), the function's context carries the transaction, so pass that context to the writes that belong to the transaction. For example, this handler records a reader's vote with a `Vote` model that has `ID`, `PostID`, and `CreatedAt` fields, then adds the vote to the post's count. If either write fails, neither write stays:

```go
func Vote(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	err = db.Transaction(r, func(ctx context.Context) error {
		vote := models.Vote{PostID: post.ID}
		if err := model.Create(ctx, &vote); err != nil {
			return err
		}

		return model.Update(ctx, &post, db.Values{"votes": db.Raw("votes + ?", 1)})
	})
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}
```

A write that receives `r` instead of `ctx` runs outside the transaction and doesn't roll back with the transaction. Your own functions join the transaction too, when you pass them `ctx`.

<a name="serializing-models"></a>
## Serializing models

You may return a model from a handler with `web.JSON`, or pass it to an [Inertia](inertia.md) page, and every field encodes under its `json` tag. A [relationship](model-relationships.md#serializing-relationships) encodes only when you load it, as long as its tag has `omitzero`.

To keep a column on the server, such as a password hash, a remember token, or an internal note, tag its field `json:"-"`. A [`crypt.Encrypted`](encryption.md#encrypting-model-columns) field without that tag makes the model fail to encode, so an encrypted secret can't reach the browser by accident:

```go
// models/user.go
type User struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Email         string    `json:"email"`
	Password      string    `json:"-"`
	RememberToken *string   `json:"-"`
	InternalNotes *string   `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
}
```

The standard `json` tag options work as they do on any Go struct, such as `omitzero` to leave out an empty value, or a name in camel case such as `json:"createdAt"`.

When a page needs a different shape than the model, such as a public profile that shows only a user's name, declare a struct for the response and copy the fields into it:

```go
type PublicProfile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func Show(r *web.Request) *web.Response {
	user, err := model.FromRoute[models.User](r, "user")
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(PublicProfile{ID: user.ID, Name: user.Name})
}
```

<a name="hooks"></a>
## Hooks

Some rules apply to every write of a model, wherever the write comes from, such as a slug that always follows an article's title, or a locked article that nobody may change. A hook is a method on the model's pointer type that runs inside each write of the model, before the row changes. A hook may change the values that the write stores. It may also return an error to stop the write, and the caller then gets that error. Implement only the hooks you need:

```go
// models/article.go
package models

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.laravel.com/db"
)

var ErrLocked = errors.New("the article is locked")

type Article struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Slug      string    `json:"slug"`
	Locked    bool      `json:"locked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (a *Article) Creating(ctx context.Context) error {
	a.Slug = slug(a.Title)

	return nil
}

func (a *Article) Updating(ctx context.Context, values db.Values) error {
	if a.Locked {
		return ErrLocked
	}
	if title, ok := values["title"].(string); ok {
		values["slug"] = slug(title)
	}

	return nil
}

func (a *Article) Deleting(ctx context.Context) error {
	if a.Locked {
		return ErrLocked
	}

	return nil
}

func slug(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), "-"))
}
```

| Hook | Receives | Runs |
| --- | --- | --- |
| `Creating(ctx)` | The model about to be inserted | Before an insert. The insert writes the changes the hook makes to the model |
| `Updating(ctx, values)` | The model as it was, and the columns about to be written | Before an update. The update writes the entries the hook adds to `values` or changes |
| `Deleting(ctx)` | The model | Before the delete |

The slug needs both hooks. `Creating` sets the slug on the new model, and `Updating` sets the slug again when the title changes. While `Updating` runs, the model still holds its old fields, and `model.Update` writes only the columns it names. So the hook reads the new title from `values`, not from `a.Title`. For `model.Save`, `values` holds every column.

When a handler passes a hook's error to `web.Fail`, Laravel responds with a `500`, as it does for any other error. To respond to a locked article with a `409` instead, check `errors.Is(err, models.ErrLocked)` and return `web.Abort(http.StatusConflict)`. You may also give the error a [status of its own](errors.md#errors-with-their-own-status) with a `StatusCode` method.

The hook and the write run in one transaction, and the hook's `ctx` carries that transaction. Run the hook's own queries with `ctx`, such as an insert into an audit table, so those queries roll back when the write fails.

Query writes, `model.Upsert`, and `model.InsertMany` change rows without reading them as models, so they skip hooks, as the [table of writes](#which-writes-run-hooks-and-events) shows.

<a name="events"></a>
## Events

Hooks run inside a write. Sometimes you want to react to a write without changing the code that makes it, such as sending a welcome email when a user signs up. After each write of one model, Laravel dispatches a `model.Created`, `model.Updated`, or `model.Deleted` [event](events.md) with the write's context. Each event's type argument is the model, so a listener for new users takes a `model.Created[models.User]`:

```go
// listeners/send_welcome_email.go
package listeners

import (
	"context"

	"go.laravel.com/model"

	"app/models"
)

func SendWelcomeEmail(ctx context.Context, e model.Created[models.User]) error {
	// Send the welcome email to e.Model.Email...

	return nil
}
```

Then register the listener in `listeners.All`:

```go
// listeners/listeners.go
var All = []laravel.Listener{
	laravel.Listen(SendWelcomeEmail),
}
```

Each event has a `Model` field. In `Created` and `Updated`, `Model` holds the row as the database stored it, and in `Deleted`, `Model` holds the model whose row is gone. When the write runs inside a [transaction](#models-in-transactions), the listener waits until the transaction commits and doesn't run after a rollback, so the email never goes out for a user who doesn't exist. A listener registered with [`laravel.ListenAtDispatch`](events.md#running-listeners-in-the-transaction) runs during the write instead, so its own writes roll back with the transaction.

Sometimes a listener only cares about one column, such as telling a user's previous email address that the address changed. `Updated` has a `Changes` field that lists each column the write changed. Each `model.Change` holds the column's name in `Column` and the column's values before and after the write in `Old` and `New`. To find one column's change, call `Changed`:

```go
func NotifyPreviousEmail(ctx context.Context, e model.Updated[models.User]) error {
	change, ok := e.Changed("email")
	if !ok {
		return nil
	}

	// Tell change.Old.(string), the previous address, that the account
	// now uses e.Model.Email...

	return nil
}
```

<a name="muting-events"></a>
### Muting events

Sometimes you need to write models without dispatching events, such as in a [seeder](seeding.md) that shouldn't send welcome emails. Pass the writes a context from `event.Muted`. Hooks still run, so a slug that `Creating` sets is still written:

```go
// database/seeders/users.go
package seeders

import (
	"context"

	"go.laravel.com/event"
	"go.laravel.com/model"

	"app/models"
)

func users(ctx context.Context) error {
	users := []models.User{
		{Name: "Taylor", Email: "taylor@laravel.com"},
		{Name: "Abigail", Email: "abigail@laravel.com"},
	}

	return model.CreateMany(event.Muted(ctx), users)
}
```

Then list the seeder in `seeders.All` as `{Name: "users", Run: users}`, as the [seeding guide](seeding.md) describes.

<a name="which-writes-run-hooks-and-events"></a>
### Which writes run hooks and events

Hooks and events run for the writes of one model. Query writes, `model.Upsert`, and `model.InsertMany` change rows without loading them, so they run neither. This table lists each write and the hook and event it runs:

| Write | Hook | Event |
| --- | --- | --- |
| `model.Create`, `model.CreateMany`, `model.CreateRelated`, and `model.CreateManyRelated` | `Creating` | `Created` |
| `model.FirstOrCreate` | `Creating` when it inserts | `Created` when it inserts |
| `model.UpdateOrCreate` | `Creating` when it inserts, or `Updating` when it finds the row | `Created` or `Updated` |
| `model.Update` and `model.Save` | `Updating` | `Updated` |
| `model.Delete` and `model.Destroy` | `Deleting` | `Deleted` for each model |
| `model.Upsert`, `model.InsertMany`, and `Update` and `Delete` on a query | None | None |

<a name="testing"></a>
## Testing

In your tests, create rows with [factories](factories.md), send a request, and check the database with `AssertModelExists` and `AssertModelMissing`. Your application's `tests.New` [refreshes the database](testing.md#refreshing-the-database), so each test starts with empty tables:

```go
// tests/feature/posts_test.go
func TestUsersCanDeleteTheirPosts(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)
	post := client.Create(factories.Post.For("user", user))

	client.ActingAs(&user).Delete(fmt.Sprintf("/posts/%d", post.ID)).AssertRedirect("/posts")

	client.AssertModelMissing(&post)
}
```

Each test's IDs depend on the rows it creates, so compare with the IDs of the models a factory returned, such as `post.ID`, rather than with a number such as `1`. To learn more about database assertions, check out the testing guide's section on [database assertions](testing.md#database-assertions).
