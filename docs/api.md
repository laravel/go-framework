# Building APIs

- [Introduction](#introduction)
- [Your first endpoint](#your-first-endpoint)
- [Defining resources](#defining-resources)
	- [Model resources](#model-resources)
	- [Custom resources](#custom-resources)
- [Authenticating requests](#authenticating-requests)
- [Creating resources](#creating-resources)
- [Querying resources](#querying-resources)
	- [Filtering and sorting](#filtering-and-sorting)
	- [Including relationships](#including-relationships)
	- [Authorizing includes](#authorizing-includes)
	- [Custom query parameters](#custom-query-parameters)
- [Documenting your API](#documenting-your-api)
	- [Describing an endpoint](#describing-an-endpoint)
	- [Describing your data](#describing-your-data)
	- [Exporting an OpenAPI document](#exporting-an-openapi-document)

<a name="introduction"></a>
## Introduction

When building an API, you often need a transformation layer between your models and the JSON responses returned to clients. For example, a client listing their projects might need each project's name and outstanding invoices, without seeing the internal notes your team keeps on the account.

Laravel's API resources let you choose the exact fields to return and the relationships a client may request, filter, or sort by. Once you're ready to share your endpoints, you can generate an [OpenAPI](https://www.openapis.org/) 3.1 document directly from your routes, resources, and validation rules using `laravel api:export`.

You can preview that specification locally with an interactive explorer, or export it and publish polished, interactive API documentation on services like [Mintlify](https://www.mintlify.com/), [Scalar](https://scalar.com/), and [ReadMe](https://readme.com/). Because the specification is generated directly from your Go types and validation rules, your API reference, request playgrounds, and generated client SDKs stay in sync as your application evolves.

<a name="your-first-endpoint"></a>
## Your first endpoint

Let's start with an endpoint that tells a client which currencies your application accepts. In `handlers/billing/billing.go`, write a [handler](handlers.md) that returns the currency codes as JSON:

```go
package billing

import "go.laravel.com/web"

func Currencies(r *web.Request) ([]string, error) {
	return []string{"USD", "EUR"}, nil
}
```

Next, register the route in `routes/api.go` by wrapping the router with `api.On` and adapting your handler with `api.Handle`. Laravel adds the `/api` prefix to routes in this file, so a client may now make a `GET` request to `/api/currencies`:

```go
package routes

import (
	"go.laravel.com/api"
	"go.laravel.com/config"
	"go.laravel.com/routing"

	"app/handlers/billing"
)

func API(route *routing.Router, cfg *config.Config) {
	v1 := api.On(route)

	v1.Get("/currencies", api.Handle(billing.Currencies)).
		Summary("List supported currencies").
		Description("Use one of these currency codes when you create an invoice.")
}
```

To try your endpoint, start your application as usual, then run `api:docs` in another terminal to open the interactive reference in [Scalar](https://scalar.com/):

```shell
laravel api:docs
```

The `api:docs` command runs a separate local server (requiring `APP_ENV=local`) rather than adding a documentation route to your application, so restart the command whenever you change an endpoint to see the updated reference.

Laravel uses `.Summary` as the endpoint's summary and `.Description` as its description. The route supplies the HTTP method and path, while the return type (`[]string`) tells clients to expect an array of strings.

Registering a route through `api.On` only adds it to your OpenAPI documentation, so you may register internal routes directly on `route` when you don't want to publish them. To control who may call a route, use [authentication](#authenticating-requests) and [authorization](authorization.md).

<a name="defining-resources"></a>
## Defining resources

Resources define the exact JSON shape your endpoints return and document each field in your OpenAPI specification. By listing only the fields you want to expose, you can add columns to your models later without accidentally leaking internal data to API clients.

You may keep resources shared across multiple endpoints in a `resources/` directory (for example, `resources/project.go`), or define a resource directly alongside the handlers that use it in `handlers/`.

<a name="model-resources"></a>
### Model resources

Most API endpoints return data backed by a [model](models.md). Suppose your application has a `Project` model with an ID, a name, a team ID, and some internal notes. Embed `api.Resource[models.Project]` in a resource struct and list only the fields your clients need:

```go
package projects

import (
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
	"app/policies"
)

type ProjectResource struct {
	api.Resource[models.Project]

	ID   int64  `json:"id" description:"The project's unique identifier."`
	Name string `json:"name" description:"The project name shown on the dashboard."`
}

func Show(r *web.Request) (ProjectResource, error) {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return ProjectResource{}, err
	}

	if err := auth.Authorize(r, policies.ViewProject(&project)); err != nil {
		return ProjectResource{}, err
	}

	return api.From[ProjectResource](project), nil
}
```

Then register the route in `routes/api.go`:

```go
v1.Get("/projects/{project}", api.Handle(projects.Show)).
	Summary("Get a project").
	Response(http.StatusForbidden, "You can't view this project.")
```

For a route like `/projects/{project}`, [route model binding](models.md#finding-a-model-from-a-route) finds the project or returns a `404` response. If the route binds a different column, such as `/projects/{project:slug}`, Laravel uses that column's type in the OpenAPI document as well. Any `description` struct tags you add to resource fields are included as field descriptions in your generated OpenAPI schema.

<a name="computed-fields"></a>
#### Computed fields

Sometimes a client needs a value your model doesn't store directly, such as a formatted identifier or a derived flag. Keep `api.Resource[models.Project]`, tag the field `api:"computed"`, and define a `Compute` method on the pointer receiver of your resource:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID       int64  `json:"id"`
	Name     string `json:"name"`
	PublicID string `json:"public_id" api:"computed"`
}

func (r *ProjectResource) Compute(project models.Project) {
	r.PublicID = fmt.Sprintf("prj_%d", project.ID)
}
```

Laravel copies the remaining columns from the model before calling `Compute`, so you can read any field on the model even when the resource also returns it directly. Because computed fields aren't database columns, you can't combine `api:"computed"` with `filterable`, `sortable`, or `includable`.

<a name="conditional-fields"></a>
#### Conditional fields

Sometimes you may want to omit a field from the JSON response entirely when it has no value or when only certain users should see it. Mark a pointer field with `omitzero` so Laravel drops the key whenever its value is `nil` (and marks the property as optional in your OpenAPI specification):

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	ArchivedAt    *time.Time `json:"archived_at,omitzero"`
	InternalNotes *string    `json:"internal_notes,omitzero" api:"manual"`
}
```

For fields that should only be revealed to certain users, `api:"manual"` tells `api.From` to leave the field `nil` instead of copying it from the model. That way it stays omitted by default until your handler explicitly populates it:

```go
user := auth.User[models.User](r)
resource := api.From[ProjectResource](project)
if user.IsAdmin() {
	resource.InternalNotes = project.InternalNotes
}

return resource, nil
```

The `omitzero` option works on custom resource structs as well.

<a name="custom-resources"></a>
### Custom resources

When an endpoint returns JSON that doesn't map directly to a database table, such as an account summary showing how many invoices a client has left to pay and how much they owe, omit `api.Resource[...]` and define a plain Go struct:

```go
type Balance struct {
	UnpaidInvoices uint32 `json:"unpaid_invoices"`
	Amount         int64  `json:"amount" description:"The outstanding balance in cents."`
}
```

You can now return `Balance{UnpaidInvoices: 2, Amount: 12500}` from a handler. Laravel serializes the struct as a JSON object and includes each field's `description` tag in your API reference.

<a name="authenticating-requests"></a>
## Authenticating requests

When you enable [personal access tokens](api-authentication.md) with `m.Tokens = true` and protect routes in `routes/api.go` with `auth.Authenticate{}`, Laravel documents those routes as bearer token endpoints automatically. Here, all three project handlers require a token, and `Index` also checks for the `projects:read` scope:

```go
package routes

import (
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/routing"

	"app/handlers/projects"
)

func API(route *routing.Router, cfg *config.Config) {
	v1 := api.On(route)

	v1.Middleware(auth.Authenticate{}).Group(func(v1 *api.Router) {
		v1.Get("/projects", api.With(projects.Index)).
			Middleware(auth.RequireScopes("projects:read"))

		v1.Get("/projects/{project}", api.Handle(projects.Show))
		v1.Post("/projects", api.With(projects.Store))
	})
}
```

Laravel also documents the `401` and `403` responses for these middleware automatically, and notes any scopes required by `auth.RequireScopes` or `auth.RequireAnyScope` in the endpoint's description.

If you use a custom [request guard](authentication.md#stateless-authentication) with `auth.Via`, chain `.Security(api.BearerSecurity())` on the route or group so Laravel documents the `Authorization: Bearer` security scheme in your OpenAPI specification:

```go
v1.Middleware(auth.Via(apitokens.User)).
	Security(api.BearerSecurity()).
	Get("/projects", api.With(projects.Index))
```

If your guard reads an API key from a custom header instead, use `.Security(api.APIKeyHeader("X-API-Key"))`. Calling `.Security` only describes how clients send a credential; attach the guard with `auth.Via(apitokens.User)` to require it on your routes. If you accept [more than one guard](authentication.md#fallback-guards), pass each security scheme to `.Security` and Laravel will list them as alternatives in the reference.

<a name="creating-resources"></a>
## Creating resources

When accepting incoming data to create a new record, define a [validated input](validation.md) for the fields the client sends and return the created resource wrapped in `api.NewCreated` so Laravel responds with a `201 Created` status:

```go
package projects

import (
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type NewProject struct {
	Name string `json:"name" description:"The project name shown on the dashboard."`
}

func (f *NewProject) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(80)),
	)
}

func Store(r *web.Request, input NewProject) (*api.Created[ProjectResource], error) {
	user := auth.User[models.User](r)
	project := models.Project{TeamID: user.TeamID, Name: input.Name}

	if err := model.Create(r, &project); err != nil {
		return nil, err
	}

	return api.NewCreated(api.From[ProjectResource](project)), nil
}
```

Register the route with `api.With` so Laravel validates the JSON body before calling `Store`:

```go
v1.Post("/projects", api.With(projects.Store)).
	Summary("Create a project").
	Description("The project belongs to your current team.").
	Example("default", projects.NewProject{Name: "Atlas"})
```

Laravel validates incoming requests against your input struct automatically and returns any validation errors as JSON. Those same validation rules are reflected in the generated OpenAPI schema so clients can see that `name` is required and limited to 80 characters.

<a name="querying-resources"></a>
## Querying resources

When exposing collections of records over an API, clients rarely want every row in the same order every time. One integration might only need active projects sorted alphabetically, while another wants recent projects along with their invoices.

Rather than hand-coding query-string parsing and allow-lists on every `GET` endpoint, Laravel lets you declare which fields on a resource may be filtered, sorted, or included, then accept `api.Query[T]` in your handler. Laravel validates the incoming query parameters, applies them to your model query, and documents every allowed filter, sort, and include in your OpenAPI specification automatically.

<a name="filtering-and-sorting"></a>
### Filtering and sorting

Often, API consumers need to filter records by a specific attribute or sort the results in a particular order. Rather than writing separate endpoints for each view, mark the fields clients may filter and sort on `ProjectResource`:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID     int64  `json:"id"`
	Name   string `json:"name" api:"sortable"`
	Status string `json:"status" api:"filterable"`
}
```

Next, accept an `api.Query[ProjectResource]` argument in your `Index` handler. Scope your base query to the projects the user is allowed to see, then pass the `api.Query` to `api.Apply` so Laravel adds the client's requested filters, sorting, and eager-loaded relationships to the query:

```go
package projects

import (
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/web"

	"app/models"
)

func Index(r *web.Request, query api.Query[ProjectResource]) (*pagination.Paginator[ProjectResource], error) {
	user := auth.User[models.User](r)

	return api.Apply(query, model.Query[models.Project]().WhereEq("team_id", user.TeamID)).
		Paginate(r, r.Page(25))
}
```

Now clients can filter by `status`, sort by `name`, and paginate the results:

```http
GET /api/projects?filter[status]=active&sort=-name&page=2
```

Each `filter[field]=value` parameter returns only rows whose column equals that exact value (for example, `filter[status]=active` matches projects where `status` is `"active"`).

The `sort` parameter orders the results by one or more `api:"sortable"` fields. Pass a field name on its own for ascending order, or prefix it with `-` for descending order:

```http
GET /api/projects?sort=name
GET /api/projects?sort=-name
```

In the example above, `Paginate` returns a [`Paginator`](pagination.md#converting-results-to-json) with the matching resources under `data`, the total count, and pagination links. You may also call `SimplePaginate`, `CursorPaginate`, or `Get` depending on how your endpoint should return results:

```go
return api.Apply(query, model.Query[models.Project]().WhereEq("team_id", user.TeamID)).
	CursorPaginate(r, r.Page(25))
```

<a name="including-relationships"></a>
### Including relationships

Sometimes API consumers need related records alongside a resource without making a second HTTP request. For example, suppose your `Project` model defines an `invoices` [relationship](model-relationships.md) and clients occasionally want a project's invoices included in the response. Define an `InvoiceResource` and add an `api:"includable"` field matching the relationship's name on `ProjectResource`:

```go
type InvoiceResource struct {
	api.Resource[models.Invoice]

	ID     int64 `json:"id"`
	Amount int64 `json:"amount"`
}

type ProjectResource struct {
	api.Resource[models.Project]

	ID       int64             `json:"id"`
	Name     string            `json:"name" api:"sortable"`
	Status   string            `json:"status" api:"filterable"`
	Invoices []InvoiceResource `json:"invoices,omitzero" api:"includable" description:"Issued invoices belonging to this project."`
}
```

Once a relationship is marked with `api:"includable"`, clients can request it using the `include` query parameter, such as `/api/projects?include=invoices`. Laravel eager loads the invoices for the entire page of projects together and includes them in the response:

```json
{
	"id": 42,
	"name": "Atlas",
	"status": "active",
	"invoices": [{ "id": 7, "amount": 12500 }]
}
```

If the client doesn't request `invoices`, Laravel omits the field from the JSON response altogether. When a project has no invoices and the client requests them, Laravel returns an empty `invoices` array. Clients may request multiple relationships at once by separating their names with commas, such as `?include=owner,invoices`.

<a name="single-and-nullable-relationships"></a>
#### Single and nullable relationships

For `belongs_to` or `has_one` relationships that return a single related model, use a pointer to the related resource type instead of a slice. If the relationship is nullable (for example, a project whose `owner` may be unassigned), wrap the pointer in `api.Included` so a missing record serializes as `null` when requested:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID    int64                       `json:"id"`
	Name  string                      `json:"name"`
	Team  *TeamResource               `json:"team,omitzero" api:"includable"`
	Owner api.Included[*UserResource] `json:"owner,omitzero" api:"includable"`
}
```

<a name="limiting-included-records"></a>
#### Limiting included records

By default, Laravel allows up to 100 related records per parent model when including a `has_many` or `belongs_to_many` relationship. To lower that cap, pass `limit` in the `api` struct tag:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID       int64             `json:"id"`
	Name     string            `json:"name"`
	Invoices []InvoiceResource `json:"invoices,omitzero" api:"includable,limit=10"`
}
```

If any parent model on the page has more related records than the limit allows, Laravel returns a `400` response instead of returning a silently truncated list. For relationships that can grow large, expose them on their own paginated endpoint instead.

<a name="loading-includes-on-a-single-model"></a>
#### Loading includes on a single model

When a `Show` endpoint already loads a model from the route, clients may still want to request related records with `?include=invoices`. Take an `api.Includes[ProjectResource]` argument instead of `api.Query[ProjectResource]`, then call `api.Load` to fetch only the requested relationships onto that model:

```go
func Show(r *web.Request, query api.Includes[ProjectResource]) (*ProjectResource, error) {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return nil, err
	}

	if err := auth.Authorize(r, policies.ViewProject(&project)); err != nil {
		return nil, err
	}

	return api.Load(r, query, &project)
}
```

Because `api.Includes` accepts only `include`, Laravel documents only the `include` parameter on `/projects/{project}` and rejects `filter` or `sort` parameters with a `400` response. When the client leaves `include` out, `api.Load` runs no extra queries.

<a name="authorizing-includes"></a>
### Authorizing includes

Sometimes a user is allowed to view a parent resource, but only certain users should be able to include a sensitive relationship, or only a subset of those related records should be returned. Use `query.HasInclude` to check whether the client requested a relationship so you can authorize it, and `.Constrain` to filter the related records before they are loaded. For example, if everyone on a team may list projects but only billing managers may view finalized invoices:

```go
func Index(r *web.Request, query api.Query[ProjectResource]) (*pagination.Paginator[ProjectResource], error) {
	user := auth.User[models.User](r)

	if query.HasInclude("invoices") {
		if err := auth.Authorize(r, policies.ViewAnyInvoices()); err != nil {
			return nil, err
		}
	}

	return api.Apply(query, model.Query[models.Project]().WhereEq("team_id", user.TeamID)).
		Constrain("invoices", func(b *model.Builder[models.Invoice]) *model.Builder[models.Invoice] {
			return b.WhereNotNull("issued_at")
		}).
		Paginate(r, r.Page(25))
}
```

While `WhereEq` limits which projects appear in the response, `Constrain` applies only to the invoices Laravel loads for those projects, so a project with only draft invoices still appears with an empty `invoices` array when requested.

<a name="custom-query-parameters"></a>
### Custom query parameters

For query parameters that don't map directly to fields on a resource, such as a date range on a billing report, define a [query string input](requests.md#query-string-input) struct and accept it with `api.With` on a `GET` route. Laravel documents each field as a separate query parameter in your OpenAPI specification along with its type and `description` tag:

```go
package billing

import (
	"go.laravel.com/date"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type ReportFilters struct {
	From date.Date `json:"from" description:"Include activity on or after this date."`
	To   date.Date `json:"to" description:"Include activity on or before this date."`
}

func (f *ReportFilters) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.From, rule.Required),
		rule.Field(&f.To, rule.Required),
	)
}

func Summary(r *web.Request, filters ReportFilters) (Balance, error) {
	// ...
}
```

<a name="documenting-your-api"></a>
## Documenting your API

When you run `laravel api:docs` or `laravel api:export`, Laravel inspects your routes, resources, and validated inputs to build an OpenAPI 3.1 specification. You may also customize how individual endpoints and data types appear, export the specification to a file, or publish it alongside handwritten guides.

<a name="describing-an-endpoint"></a>
### Describing an endpoint

Routes registered through `api.On` (and `api.Endpoint` values) accept optional metadata methods to customize how an endpoint appears in your generated OpenAPI specification.

<a name="operation-ids-and-tags"></a>
#### Operation IDs and tags

In OpenAPI, every endpoint has a unique identifier called an `operationId` (such as `createProject`) and a tag that groups related endpoints in your reference sidebar (such as **Projects**). SDK generators use the operation ID as the method name in generated clients, and documentation sites use it for endpoint permalinks.

By default, Laravel derives both from your handler package and function name, so `projects.Store` appears under **Projects** with the operation ID `createProject`. To pin them so renaming or moving a handler later won't break generated SDKs or documentation links, set `.ID` and `.Tag` explicitly:

```go
v1.Post("/projects", api.With(projects.Store)).
	ID("createProject").
	Tag("Projects")
```

<a name="custom-responses"></a>
#### Custom responses

Laravel infers the successful response status and schema from your handler's return type (`200` for plain types, `201` for `*api.Created[T]`, `202` for `*api.Accepted[T]`, and `204` for `api.NoContent` or `api.Action`) and automatically documents framework errors such as `404` for a missing model. To document additional status codes your handler may return, such as a `409 Conflict` when a project name is already taken, chain `.Response(...)` on the route:

```go
v1.Post("/projects", api.With(projects.Store)).
	Response(
		http.StatusConflict,
		"The team already has a project by that name.",
		projects.ProjectConflict{},
	)
```

You may omit the response type to supply a description alone. If you build a `*web.Response` manually with `api.Raw`, you may also specify an explicit success response, such as `.Response(http.StatusOK, "The requested project.", projects.ProjectResource{})`, which replaces the response Laravel would otherwise infer from the return type.

<a name="request-examples"></a>
#### Request examples

To include a sample request body in your API reference, chain `.Example` on the route:

```go
v1.Post("/projects", api.With(projects.Store)).
	Example("default", projects.NewProject{Name: "Atlas"})
```

Laravel validates each example against your handler's request body type and validation rules when exporting, so `laravel api:export` fails if you rename a field or change its type without updating the example.

<a name="describing-your-data"></a>
### Describing your data

Laravel automatically generates schemas for your input, query, and resource structs. For other types that serialize to JSON, such as a shared enum, implement `api.SchemaProvider` so they appear with their allowed values in your OpenAPI specification:

```go
type Status string

const (
	StatusActive   Status = "active"
	StatusOnHold   Status = "on_hold"
	StatusArchived Status = "archived"
)

func (Status) OpenAPISchema() map[string]any {
	return map[string]any{
		"type": "string",
		"enum": []any{StatusActive, StatusOnHold, StatusArchived},
	}
}
```

<a name="exporting-an-openapi-document"></a>
### Exporting an OpenAPI document

When you're ready to publish your API documentation or feed your specification into a client SDK generator, run the `api:export` command to write a self-contained OpenAPI 3.1 document to disk:

```shell
laravel api:export --output docs/openapi.json
```

The exported file includes all of your API routes registered through `api.On` along with every request, response, and resource schema they reference.

By default, Laravel uses your application's `APP_NAME` and `APP_URL` as the API's title and server URL. To customize the title, version, or server URL (for example, to point interactive playgrounds at a sandbox environment), set these environment variables in `.env`, omitting the `/api` prefix from `API_SERVER` since your routes already include it:

```ini
API_TITLE="Projects API"
API_VERSION=1.0.0
API_SERVER=https://sandbox.example.com
```
