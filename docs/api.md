# Building APIs

- [Introduction](#introduction)
- [Your first endpoint](#your-first-endpoint)
- [Writing resources](#writing-resources)
    - [Returning a model](#returning-a-model)
    - [Computed fields](#computed-fields)
    - [Creating and updating records](#creating-and-updating-records)
    - [Custom status codes and headers](#custom-status-codes-and-headers)
- [Authenticating requests](#authenticating-requests)
- [Listing resources](#listing-resources)
    - [Filtering and sorting](#filtering-and-sorting)
    - [Including relationships](#including-relationships)
    - [Authorizing an include](#authorizing-an-include)
    - [Pagination](#pagination)
- [Documenting your API](#documenting-your-api)
    - [Describing an endpoint](#describing-an-endpoint)
    - [Describing your data](#describing-your-data)
    - [Exporting an OpenAPI document](#exporting-an-openapi-document)
    - [Publishing with Mintlify](#publishing-with-mintlify)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

When you build an API, you decide which parts of your application to share with other developers. For example, a client listing its projects might need each project's name and live URL, without seeing the internal notes your team stores on the same table.

Laravel's `api` package gives you typed endpoints, model-backed resources, declarative filtering and sorting, bounded relationship includes, and automatic [OpenAPI](https://www.openapis.org/) 3.1.2 documentation. Because your handlers declare their input and output types directly in Go, your runtime behavior and your published API specification stay in sync without hand-written schemas or code generators.

<a name="your-first-endpoint"></a>
## Your first endpoint

Let's start with an endpoint that tells a client which currencies your application accepts. In `handlers/billing/billing.go`, write a typed Go function that returns the currency codes and an error:

```go
package billing

import "go.laravel.com/web"

func Currencies(r *web.Request) ([]string, error) {
	return []string{"USD", "EUR", "GBP"}, nil
}
```

Next, register the endpoint in `routes/api.go` by wrapping the router with `api.On` and adapting your handler with `api.Handle`. Laravel adds the `/api` prefix to routes in this file, so clients can make a `GET` request to `/api/currencies`:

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
		Description("Use one of these currency codes when you create an invoice.").
		Tag("Billing")
}
```

Every route registered through `api.On` is a standard route on your application's `routing.Router`, so prefixes, route names, middleware, constraints, timeouts, and `route:list` all work as usual. Plain routes registered directly on `route` without `api.On` stay out of your OpenAPI document, so internal endpoints never leak into public documentation.

When `APP_ENV` is `local`, Laravel automatically serves interactive documentation powered by [Scalar](https://scalar.com/) at `/docs/api` (with the live OpenAPI JSON at `/docs/api/openapi.json`). You may also run the standalone documentation server with the `api:docs` command:

```shell
go run . api:docs
```

<a name="writing-resources"></a>
## Writing resources

A resource is a Go struct that defines the JSON shape a client receives. For data that doesn't come straight from a single database table, return any struct with `json` tags:

```go
package projects

import "time"

type HealthStatus struct {
	Status    string    `json:"status"`
	CheckedAt time.Time `json:"checked_at"`
}
```

<a name="returning-a-model"></a>
### Returning a model

When an endpoint returns a database [model](models.md), define a resource struct that embeds `api.Resource[M]` so only the fields you declare leave your application. Laravel matches each exported field to a column on `M` by its `json` tag or snake-case name (or an explicit `api:"column=..."` tag) and verifies the mapping when building your API specification:

```go
package projects

import (
	"time"

	"go.laravel.com/api"

	"app/models"
)

type ProjectResource struct {
	api.Resource[models.Project]

	ID        int64     `json:"id" api:"sort"`
	Name      string    `json:"name" api:"filter,sort"`
	Slug      string    `json:"slug" api:"filter"`
	Region    string    `json:"region" api:"filter,sort"`
	Status    string    `json:"status" api:"filter"`
	CreatedAt time.Time `json:"created_at" api:"sort"`
}
```

Project a single model with `api.From[ProjectResource](project)` or a slice with `api.FromSlice[ProjectResource](rows)`. Because `ProjectResource` embeds `api.Resource[models.Project]`, the compiler checks that you pass a `models.Project`:

```go
func Show(r *web.Request) (*ProjectResource, error) {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return nil, err
	}

	if err := auth.Authorize(r, policies.ViewProject(&project)); err != nil {
		return nil, err
	}

	res := api.From[ProjectResource](project)

	return &res, nil
}
```

Register the route with `api.Handle`. Because `Show` returns `*ProjectResource` and `ProjectResource` embeds `api.Resource[models.Project]`, Laravel automatically infers the OpenAPI type of `{project}` from `models.Project`'s route key, or from the explicit column if your route uses `{project:slug}`:

```go
v1.Get("/projects/{project}", api.Handle(projects.Show)).
	Name("projects.show").
	Summary("Show a project")
```

<a name="computed-fields"></a>
### Computed fields

Some response fields are derived from a model rather than stored in a single column, such as a public deployment URL. Tag the field `api:"computed"` and define a `Compute` method on the pointer receiver of your resource:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID        int64  `json:"id" api:"sort"`
	Name      string `json:"name" api:"filter,sort"`
	DeployURL string `json:"deploy_url" api:"computed"`
}

func (r *ProjectResource) Compute(p models.Project) {
	r.DeployURL = "https://" + p.Slug + ".example.app"
}
```

Laravel copies every mapped column and loaded relationship onto the resource first, then calls `Compute` so you only fill in the derived fields.

<a name="creating-and-updating-records"></a>
### Creating and updating records

To accept a validated JSON request body, declare your [validation](validation.md) struct as the second parameter of your handler and wrap the handler with `api.With`:

```go
package projects

import (
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
	"app/policies"
)

type CreateProject struct {
	Name   string `json:"name" description:"Display name for the project" example:"Billing API"`
	Region string `json:"region" example:"us-east-1"`
}

func (f *CreateProject) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Min(2), rule.Max(80)),
		rule.Field(&f.Region, rule.Required, rule.In("us-east-1", "eu-west-1", "ap-south-1")),
	)
}

func Store(r *web.Request, input CreateProject) (*api.Created[ProjectResource], error) {
	if err := auth.Authorize(r, policies.CreateProject()); err != nil {
		return nil, err
	}

	project := models.Project{
		TeamID: currentTeam(r).ID,
		Name:   input.Name,
		Region: input.Region,
		Status: "active",
	}

	if err := model.Create(r, &project); err != nil {
		return nil, err
	}

	return api.NewCreated(api.From[ProjectResource](project)), nil
}
```

Before calling `Store`, Laravel runs `r.Validate[CreateProject]()`, checking `Authorize` (if defined) and every rule in `Rules()`. Validation failures return a `422 Unprocessable Entity` JSON response, and Laravel reads your `Rules()` directly to populate `required`, `minLength`, `maxLength`, `minimum`, `maximum`, `enum`, `format`, and `pattern` in OpenAPI.

For partial `PATCH` updates, wrap optional fields in `validation.Sometimes[T]` so omitted fields skip validation rules, stay optional in OpenAPI, and are skipped automatically when passed to `model.Update`:

```go
type UpdateProject struct {
	Name   validation.Sometimes[string]  `json:"name"`
	Region validation.Sometimes[string]  `json:"region"`
	Notes  validation.Sometimes[*string] `json:"notes"`
}

func (f *UpdateProject) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Min(2), rule.Max(80)),
		rule.Field(&f.Region, rule.Required, rule.In("us-east-1", "eu-west-1", "ap-south-1")),
	)
}

func Update(r *web.Request, input UpdateProject) (*ProjectResource, error) {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return nil, err
	}

	if err := auth.Authorize(r, policies.UpdateProject(&project)); err != nil {
		return nil, err
	}

	if err := model.Update(r, &project, db.Values{
		"name":   input.Name,
		"region": input.Region,
		"notes":  input.Notes,
	}); err != nil {
		return nil, err
	}

	res := api.From[ProjectResource](project)

	return &res, nil
}
```

For endpoints that return `204 No Content`, such as deleting a record, return only an `error` and register the handler with `api.Action` (or `api.ActionWith` if it accepts a validated input):

```go
func Destroy(r *web.Request) error {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return err
	}

	if err := auth.Authorize(r, policies.DeleteProject(&project)); err != nil {
		return err
	}

	return model.Delete(r, &project)
}
```

<a name="custom-status-codes-and-headers"></a>
### Custom status codes and headers

Laravel maps handler return types to HTTP status codes and OpenAPI responses automatically:

| Return type | Status | OpenAPI body |
| --- | --- | --- |
| `T`, `*T`, `[]T`, paginators | `200 OK` | JSON schema for `T` (or paginator) |
| `*api.Created[T]` (`api.NewCreated`) | `201 Created` | JSON schema for `T` |
| `*api.Accepted[T]` (`api.NewAccepted`) | `202 Accepted` | JSON schema for `T` |
| `api.NoContent` or `api.Action` | `204 No Content` | None |
| `*api.Response[T]` (`api.JSON`) | `200 OK` | JSON schema for `T` |

Call `.WithHeader` or `.WithCookie` on `*api.Created[T]`, `*api.Accepted[T]`, or `*api.Response[T]` to attach response headers while keeping the static schema type:

```go
location, err := urls.Route(r, "projects.show", &project)
if err != nil {
	return nil, err
}

return api.NewCreated(api.From[ProjectResource](project)).
	WithHeader("Location", location), nil
```

If an endpoint needs a different status code, streams bytes, serves a download, or builds a custom `*web.Response` directly, adapt it with `api.Raw(handler)` and describe its responses with `.Response(...)`.

<a name="authenticating-requests"></a>
## Authenticating requests

Protect API routes with the same [API authentication](api-authentication.md) middleware you already use across Laravel, including personal access tokens, stateful SPA cookies, token scopes, and custom `auth.Via` request guards:

```go
func API(route *routing.Router, cfg *config.Config) {
	v1 := api.On(route.Prefix("/v1"))

	v1.Tag("Projects").Middleware(auth.Authenticate{}).Group(func(v1 *api.Router) {
		v1.Get("/projects", api.With(projects.Index)).
			Name("projects.index").
			Summary("List projects").
			Middleware(auth.RequireScopes("projects:read"))

		v1.Post("/projects", api.With(projects.Store)).
			Name("projects.store").
			Summary("Create a project").
			Middleware(auth.RequireAnyScope("projects:write", "projects:admin"))
	})
}
```

Laravel inspects each route's middleware stack automatically when generating OpenAPI:

- When `m.Tokens` is enabled and a route uses `auth.Authenticate`, Laravel adds an HTTP Bearer security scheme and a `401` response.
- When `m.StatefulAPI` is enabled, Laravel also documents cookie-based session authentication alongside or instead of Bearer tokens.
- When a route uses `auth.RequireScopes` or `auth.RequireAnyScope`, Laravel adds a `403` response and notes the required scopes in the endpoint's description while keeping valid OpenAPI 3.1 Bearer security requirements.
- When a route uses `middleware.Throttle`, Laravel adds a `429` response.

For a custom `auth.Via` request guard that reads a header such as `X-API-Key`, declare the security scheme on the route or group with `.Security(...)`:

```go
v1.Get("/webhooks/{hook}", api.Handle(webhooks.Show)).
	Middleware(auth.Via(checkAPIKey)).
	Security(api.APIKeyHeader("X-API-Key"))
```

If an endpoint inside an authenticated group should allow unauthenticated requests, chain `.Public()` on that route to exclude the group's authentication middleware and omit security requirements from OpenAPI.

<a name="listing-resources"></a>
## Listing resources

Collection endpoints often let clients filter, sort, and include related records. Instead of parsing query parameters by hand in every handler, declare `api.Query[ProjectResource]` as the handler's second argument and pass it to `api.Apply` alongside your scoped `model.Builder`:

```go
func Index(r *web.Request, q api.Query[ProjectResource]) (*pagination.Paginator[ProjectResource], error) {
	team := currentTeam(r)

	return api.Apply(q, model.Query[models.Project]().WhereEq("team_id", team.ID).Latest("id")).
		Paginate(r, r.Page(25))
}
```

Always apply tenant and authorization scopes (such as `WhereEq("team_id", team.ID)`) to the base `model.Builder` before calling `api.Apply`. If a client sends an unknown filter, disallowed sort field, invalid filter value, or unknown include, Laravel responds with `400 Bad Request` before running the query.

<a name="filtering-and-sorting"></a>
### Filtering and sorting

Fields tagged `api:"filter"` on your resource accept `?filter[field]=value` exact matches, and fields tagged `api:"sort"` accept `?sort=field` (ascending) or `?sort=-field` (descending), including comma-separated lists like `?sort=-created_at,name`. When a client sends `?sort=`, Laravel replaces any default `OrderBy` on your base query.

For filters that don't map to a simple equality check, such as a search term, declare the filter on the route with `.Filter(name, description)` (which allows it during query parsing and documents it in OpenAPI) and apply it with `.Filter(...)` on `ResourceQuery`:

```go
return api.Apply(q, model.Query[models.Project]().WhereEq("team_id", team.ID)).
	Filter("search", func(b *model.Builder[models.Project], term string) *model.Builder[models.Project] {
		return b.Where("name", "like", "%"+term+"%")
	}).
	Paginate(r, r.Page(25))
```

If a `GET` endpoint needs custom query parameters instead of `api.Query[R]`, pass any validation struct to `api.With`. On `GET`, `HEAD`, and `DELETE` routes, Laravel binds and validates the struct strictly from the query string and returns `400 Bad Request` if any parameter fails binding or validation.

<a name="including-relationships"></a>
### Including relationships

Tag relationship fields on your resource with `api:"include"` so clients can opt in to direct relationships via `?include=owner,deployments`. Add `limit=N` to collection relationships to cap how many related rows a single parent may return:

```go
type ProjectResource struct {
	api.Resource[models.Project]

	ID          int64                        `json:"id" api:"sort"`
	Name        string                       `json:"name" api:"filter,sort"`
	Owner       *UserResource                `json:"owner,omitzero" api:"include"`
	ArchivedBy  api.Included[*UserResource]  `json:"archived_by,omitzero" api:"include"`
	Deployments []DeploymentResource         `json:"deployments,omitzero" api:"include,limit=50"`
}
```

Relationships are omitted from JSON unless the client explicitly requests them in `?include=`. When requested, an empty collection serializes as `[]`, and wrapping a nullable single relationship in `api.Included[*UserResource]` serializes a loaded `nil` record as `"archived_by": null` instead of omitting the key.

Nested includes such as `?include=deployments.author` are rejected with `400 Bad Request`. When a collection include with `limit=50` has more than 50 related rows for any parent record on the page, Laravel returns `400 Bad Request` rather than silently truncating the list, guiding callers to a dedicated paginated endpoint for that relationship.

For single-record endpoints such as `Show`, accept `api.Includes[ProjectResource]` and call `api.Load`:

```go
func Show(r *web.Request, inc api.Includes[ProjectResource]) (*ProjectResource, error) {
	project, err := model.FromRoute[models.Project](r)
	if err != nil {
		return nil, err
	}

	if err := auth.Authorize(r, policies.ViewProject(&project)); err != nil {
		return nil, err
	}

	return api.Load(r, inc, &project)
}
```

<a name="authorizing-an-include"></a>
### Authorizing an include

To enforce tenant boundaries, soft-visibility filters, or ordering on an included relationship, chain `.Constrain` on `ResourceQuery` or `api.Includes`. The callback runs only when the client requests that include:

```go
return api.Apply(q, model.Query[models.Project]().WhereEq("team_id", team.ID)).
	Constrain("deployments", func(b *model.Builder[models.Deployment]) *model.Builder[models.Deployment] {
		return b.WhereEq("team_id", team.ID).Latest("id")
	}).
	Paginate(r, r.Page(25))
```

On single-record endpoints, call `inc.Constrain(...)` before `api.Load`, or inspect `inc.Has("deployments")` to run a policy check before loading sensitive relationships:

```go
if inc.Has("deployments") {
	if err := auth.Authorize(r, policies.ViewDeployments(&project)); err != nil {
		return nil, err
	}
}

return api.Load(r, inc.Constrain("deployments", func(b *model.Builder[models.Deployment]) *model.Builder[models.Deployment] {
	return b.WhereEq("team_id", project.TeamID).Latest("id")
}), &project)
```

<a name="pagination"></a>
### Pagination

`ResourceQuery` supports all three [paginators](pagination.md) (`Paginate`, `SimplePaginate`, and `CursorPaginate`), as well as `Get` and `First`. Each paginator preserves active filters, sorts, and includes in its page URLs and emits the matching OpenAPI schema (`Paginator`, `SimplePaginator`, or `CursorPaginator`) along with the `page` or `cursor` query parameter. When a client sorts a cursor-paginated query by a non-unique column, Laravel appends the model's primary key as a tie-breaker so pages stay consistent.

<a name="documenting-your-api"></a>
## Documenting your API

Configure your API's title, version, description, and servers in `bootstrap/app.go` through `laravel.Options.API`:

```go
API: api.Config{
	Title:       "Acme API",
	Version:     "1.0.0",
	Description: "Manage projects, environments, and deployments.",
	Servers: []api.Server{
		{URL: "https://api.acme.test", Description: "Production"},
	},
},
```

In `local` environments, Laravel mounts Scalar at `/docs/api` whenever your application registers at least one API endpoint. Set `DocsPath` to change that path, or set `DocsPath: "-"` to disable the mounted route. Outside `local`, Laravel never mounts the documentation route automatically.

<a name="describing-an-endpoint"></a>
### Describing an endpoint

Chain metadata methods on either the route or the `api.Endpoint` value itself. Keeping metadata on a package-level `api.Endpoint` lets `routes/api.go` stay short and works with `v1.Resource(...)`:

```go
v1.Post("/projects", api.With(projects.Store)).
	Name("projects.store").
	Summary("Create a project").
	Description("Creates a new project in the authenticated user's current team.").
	Example("basic", projects.CreateProject{
		Name:   "Billing API",
		Region: "us-east-1",
	}).
	Response(http.StatusConflict, "A project with that slug already exists.")
```

Every `.Example(...)` is checked against the input type, its static `Rules()`, and its generated JSON Schema whenever you build or export the OpenAPI document, catching stale examples in tests and CI.

When a route parameter cannot be inferred from a `Where` constraint (such as `routing.UUID` or `routing.Number`) or from the endpoint's resource model, such as on a `DELETE` route returning only an `error`, describe it with `.Param(...)`:

```go
v1.Delete("/projects/{project}", api.Action(projects.Destroy)).
	Name("projects.destroy").
	Summary("Delete a project").
	Param("project", api.ModelParam[models.Project]().Description("The project ID"))
```

<a name="describing-your-data"></a>
### Describing your data

Add `description`, `example`, and `deprecated:"true"` struct tags to your request and resource structs to document individual fields in OpenAPI:

```go
type CreateProject struct {
	Name   string `json:"name" description:"Display name shown in the dashboard" example:"Billing API"`
	Region string `json:"region" description:"Primary deployment region" example:"us-east-1"`
	Legacy bool   `json:"legacy,omitempty" deprecated:"true"`
}
```

Custom Go types that need bespoke JSON Schema output may implement `api.SchemaProvider` with an `OpenAPISchema() map[string]any` method.

<a name="exporting-an-openapi-document"></a>
### Exporting an OpenAPI document

Run `api:export` to print your OpenAPI 3.1.2 JSON to standard output, or pass `--output` to write it to a file for documentation sites and client generators such as `openapi-typescript`:

```shell
go run . api:export --output docs/openapi.json
```

`api:export` validates duplicate operation IDs, resource tags, and every request example without requiring a live database connection, so you can run it directly in CI.

<a name="publishing-with-mintlify"></a>
### Publishing with Mintlify

Point your [Mintlify](https://mintlify.com/) `docs.json` configuration at the exported `openapi.json` file alongside any hand-written Markdown guides (such as authentication or rate-limiting overviews):

```json
{
	"navigation": {
		"tabs": [
			{
				"tab": "API Reference",
				"groups": [
					{
						"group": "Getting Started",
						"pages": ["api/authentication", "api/errors"]
					},
					{
						"group": "Endpoints",
						"openapi": "docs/openapi.json"
					}
				]
			}
		]
	}
}
```

<a name="testing"></a>
## Testing

You can test API endpoints with the same `laraveltest` JSON helpers and token scope utilities described in [Testing](testing.md) and [API Authentication](api-authentication.md), and call `api.DocumentFor(client.Context())` in a test to verify your OpenAPI specification, resource tags, and request examples stay valid on every commit:

```go
func TestOpenAPISpecIsValid(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options())

	doc, err := api.DocumentFor(client.Context())
	if err != nil {
		t.Fatalf("invalid OpenAPI spec: %v", err)
	}

	if _, ok := doc.Paths["/api/v1/projects"]["post"]; !ok {
		t.Fatal("expected POST /api/v1/projects in OpenAPI spec")
	}
}
```
