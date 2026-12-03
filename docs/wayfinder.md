# Wayfinder

- [Introduction](#introduction)
- [Generating TypeScript](#generating-typescript)
    - [Where files are written](#where-files-are-written)
    - [Command options](#command-options)
    - [Configuration](#configuration)
    - [Keeping files up to date](#keeping-files-up-to-date)
- [Linking to routes](#linking-to-routes)
    - [Route parameters](#route-parameters)
    - [Query strings](#query-strings)
    - [Forms](#forms)
    - [Handlers with several routes](#handlers-with-several-routes)
    - [Named routes](#named-routes)
- [Types](#types)
    - [Models](#models)
    - [Enums](#enums)
    - [Form input](#form-input)
    - [Inertia pages and shared data](#inertia-pages-and-shared-data)
    - [Other types](#other-types)
- [Broadcasting](#broadcasting)
- [Environment variables](#environment-variables)
- [Leaving things out](#leaving-things-out)
- [Renaming types](#renaming-types)
- [Deploying](#deploying)
- [Differences from PHP Wayfinder](#differences-from-php-wayfinder)

<a name="introduction"></a>
## Introduction

Your frontend and your backend share a lot of knowledge. A page that links to a post needs the post's URL, and a component that shows a post needs to know which fields it has. [Wayfinder](https://github.com/laravel/wayfinder) generates that knowledge as TypeScript, so your frontend calls `show(post)` instead of building `/posts/${post.id}` by hand, and TypeScript points out every call that no longer matches when a route or a model changes.

Laravel's Wayfinder writes the same files PHP Wayfinder writes. A route's function, the helper it imports, and the layout of `types.d.ts` match PHP Wayfinder's, so the functions work with [Inertia's](inertia.md) `Link`, `router.visit`, and `useForm` the same way they do in a Laravel PHP application.

For example, imagine a handler in `handlers/posts/posts.go` that shows a post:

```go
package posts

import (
	"go.laravel.com/inertia"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Show(r *web.Request) *web.Response {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}

	return inertia.Render("Posts/Show", inertia.Props{"post": post})
}
```

A component that links to the post imports the handler's function and the `Post` model's type:

```tsx
import { Link } from '@inertiajs/react';
import { show } from '@/wayfinder/app/handlers/posts';
import type { app } from '@/wayfinder/types';

export default function PostLink({ post }: { post: app.models.Post }) {
    return <Link href={show(post)}>{post.title}</Link>;
}
```

> [!NOTE]
> The examples on this page import from `@/wayfinder`, which assumes your Vite configuration maps `@` to `resources/js`, as the starter kits do.

<a name="generating-typescript"></a>
## Generating TypeScript

To generate your TypeScript, run the `wayfinder:generate` [console command](console.md):

```shell
laravel wayfinder:generate
```

The command reads your routes and your Go source. It doesn't connect to your database or any other service, so you may run it on any machine, including a build server.

<a name="where-files-are-written"></a>
### Where files are written

By default, Laravel writes the files to `resources/js/wayfinder`:

| File | Holds |
| --- | --- |
| `index.ts` | The helper every route function imports. |
| `app/handlers/posts.ts` | The functions of the handlers in the `app/handlers/posts` package. |
| `app/handlers/settings/Profile.ts` | The functions of the methods of a receiver type, such as `(*Profile).Edit`. |
| `routes/...` | The functions of your [named routes](#named-routes). |
| `types.d.ts` | Your models, enums, form input, and Inertia pages, as [types](#types). |
| `app/models/Status.ts` | The values of an [enum](#enums). |
| `inertia-config.d.ts` | Your shared props, for Inertia's page props. |
| `vite-env.d.ts` | Your `VITE_` [environment variables](#environment-variables). |
| `broadcast-channels.ts`, `broadcast-events.ts` | Your [broadcast](#broadcasting) channels and events. |

Each directory also gets an `index.ts` file that exports everything in it. Dots in an import path become underscores, so a handler in `example.com/billing` is written to `example_com/billing.ts`.

Each file Laravel writes, except the helper, begins with a comment saying so. Laravel only replaces or removes files with that comment, so your own files are safe, even in the same directory. When one of your files is in the way of a generated file, the command fails instead of replacing it.

<a name="command-options"></a>
### Command options

The command accepts PHP Wayfinder's options, along with `--check`:

| Option | Description |
| --- | --- |
| `--path=<directory>` | Write into another directory. A relative path resolves against your application's root. |
| `--base-path=<directory>` | Read the Go module in another directory, relative to your application's root, along with its `.env` and `package.json` files. The directory must hold a `go.mod` file. |
| `--app-path=<directories>` | Only read the packages in these comma-separated directories, relative to the module's root, such as `handlers,models`. This limits the [types](#types), Inertia pages, and broadcasting Laravel finds, not the routes. |
| `--check` | Write nothing, list the files that are out of date, and fail if there are some. |
| `--fresh` | Accepted for compatibility with PHP Wayfinder. Laravel keeps no cache, so every run reads your source afresh. |
| `--skip-actions`, `--skip-routes` | Don't generate the handlers' files or the `routes` directory, for the [Vite plugin](#keeping-files-up-to-date). |
| `--with-form`, `--skip-database` | Accepted for the Vite plugin. They have no effect: the [configuration](#configuration) decides the `.form` variants. |

<a name="configuration"></a>
### Configuration

What the command generates is set by `WAYFINDER_*` environment variables, which you may set in your `.env` file. The `WAYFINDER_GENERATE_*` variables are the ones PHP Wayfinder's `config/wayfinder.php` reads. PHP Wayfinder sets ignored routes in that file instead, so the two `WAYFINDER_IGNORE_*` variables are Laravel for Go's own:

| Variable | Default | Description |
| --- | --- | --- |
| `WAYFINDER_GENERATE_ROUTE_ACTIONS` | `true` | Generate the handlers' files. |
| `WAYFINDER_GENERATE_NAMED_ROUTES` | `true` | Generate the `routes` directory. |
| `WAYFINDER_GENERATE_FORM_VARIANT` | `true` | Generate the [`.form` variants](#forms). |
| `WAYFINDER_IGNORE_ROUTE_NAMES` | | Comma-separated route names to leave out, where `*` matches anything, such as `admin.*`. |
| `WAYFINDER_IGNORE_ROUTE_URLS` | | Comma-separated URIs to leave out, without their leading slash or domain, such as `internal/*`. |
| `WAYFINDER_GENERATE_MODELS` | `true` | Declare the [models](#models) your handlers query. |
| `WAYFINDER_GENERATE_INERTIA_SHARED_DATA` | `true` | Declare your [shared props](#inertia-pages-and-shared-data). |
| `WAYFINDER_GENERATE_INERTIA_COMPONENT` | `false` | Name the [Inertia component](#inertia-pages-and-shared-data) a route renders in its functions. |
| `WAYFINDER_GENERATE_BROADCAST_CHANNELS` | `true` | Generate your [broadcast](#broadcasting) channels. |
| `WAYFINDER_GENERATE_BROADCAST_EVENTS` | `true` | Generate your broadcast events. |
| `WAYFINDER_GENERATE_ENVIRONMENT_VARIABLES` | `true` | Declare your `VITE_` [environment variables](#environment-variables). |
| `WAYFINDER_GENERATE_ENUMS` | `true` | Generate every exported [enum](#enums). |

Your code may also read them from `config.From(ctx).Wayfinder`.

<a name="keeping-files-up-to-date"></a>
### Keeping files up to date

While you work locally, you won't usually need to run the command yourself. When your application's environment is `local` and it has a `resources/js` directory, `serve` updates `resources/js/wayfinder` each time it starts. Laravel doesn't rewrite files that haven't changed, so Vite only reloads the page when something actually changes.

To regenerate the files while Vite runs, you may also use the [Wayfinder Vite plugin](https://www.npmjs.com/package/@laravel/vite-plugin-wayfinder). Its defaults watch PHP files, so set `command` to the Go command and `patterns` to the Go files that should trigger a new run:

```ts
import { wayfinder } from '@laravel/vite-plugin-wayfinder';
import { defineConfig } from 'vite';

export default defineConfig({
    plugins: [
        // ...
        wayfinder({
            command: 'go run . wayfinder:generate',
            patterns: ['routes/**/*.go', 'handlers/**/*.go', 'models/**/*.go'],
        }),
    ],
});
```

The plugin's `actions: false` and `routes: false` options still apply. Its `formVariants` option doesn't: set `WAYFINDER_GENERATE_FORM_VARIANT` in your [configuration](#configuration) instead.

You may commit the generated files, so your editor always has them. If you do, run the command with `--check` in your CI, so a file nobody regenerated fails the build:

```shell
laravel wayfinder:generate --check
```

<a name="linking-to-routes"></a>
## Linking to routes

Each exported handler that a route uses gets a function named after it in camel case, which returns the URL and method of its route:

```ts
import { show, store } from '@/wayfinder/app/handlers/posts';

show(1); // { url: '/posts/1', method: 'get' }
show.url(1); // '/posts/1'
show.head(1); // { url: '/posts/1', method: 'head' }
show.definition; // { methods: ['get', 'head'], url: '/posts/{post}' }

store(); // { url: '/posts', method: 'post' }
```

Each file's default export holds all of its functions, so you may also write `posts.show(post)`. When a handler's name is reserved in JavaScript, such as `Delete`, its function is named `deleteMethod`, and the default export keeps the `delete` key.

Function literals, redirects, and routes registered with `View`, `Inertia`, or `Handle` don't get a handler function, but you may still reach them by [name](#named-routes).

<a name="route-parameters"></a>
### Route parameters

You may pass a route's parameters as an object, as an array in the order they appear in the URI, or, when the route has only one parameter, as the value itself:

```ts
import { edit } from '@/wayfinder/app/handlers/comments';

// Route: /posts/{post}/comments/{comment}/edit
edit({ post: 1, comment: 7 });
edit([1, 7]);
```

You may leave out optional parameters such as `{year?}`, and wildcard parameters such as `{path...}` accept a value with slashes. A route on a domain such as `{team}.example.com` also takes the domain's parameters.

When a handler finds a model with `model.FromRoute` or `model.FromRouteBy`, you may pass the model itself, and Laravel uses whichever field the route looks the model up by:

```ts
show(post); // Any object with an `id` works...
show({ id: 1 });
```

The field is the column passed to `FromRouteBy`, a column in the URI such as `{post:slug}`, the string the model's [`RouteKeyName` method](models.md#finding-a-model-from-a-route) returns, or `id`, in that order. Calls on `model.Query` and `model.Related` builders count too.

<a name="query-strings"></a>
### Query strings

Every function accepts an options object as its last argument. Use `query` to set the URL's query string, or `mergeQuery` to merge values into the current page's query string:

```ts
index({ query: { page: 2 } }); // { url: '/posts?page=2', method: 'get' }
index.url({ mergeQuery: { sort: 'title' } });
```

<a name="forms"></a>
### Forms

HTML forms can only send `GET` and `POST` requests. When you're building a plain `<form>`, each function's `form` variant returns its `action` and `method` attributes, and sends any other method in the `_method` query parameter that Laravel reads:

```tsx
import { update } from '@/wayfinder/app/handlers/posts';

<form {...update.form(post)}>{/* ... */}</form>;
// action="/posts/1?_method=PATCH" method="post"
```

When a route accepts several methods, `form` uses the first one. You may choose another by name, such as `update.form.patch(post)`.

<a name="handlers-with-several-routes"></a>
### Handlers with several routes

Sometimes a single handler serves more than one route:

```go
route.Get("/archive", posts.Archive)
route.Get("/archive/all", posts.Archive)
```

Since the function can't know which route you mean, it becomes an object with a function for each route, keyed by URI:

```ts
import { archive } from '@/wayfinder/app/handlers/posts';

archive['/archive/all'].url(); // '/archive/all'
```

When two of the routes share a URI and only differ by method, their keys begin with the methods, such as `'post /archive'`.

<a name="named-routes"></a>
### Named routes

Every [named route](routing.md#named-routes) also gets a function in the `routes` directory, grouped by the dots in its name. A function literal or an `Inertia` route has no handler function, but it may still have a name:

```go
route.Inertia("/dashboard", "dashboard").Name("dashboard")
route.Patch("/settings/profile", profile.Update).Name("profile.update")
```

```ts
import { dashboard } from '@/wayfinder/routes';
import { update } from '@/wayfinder/routes/profile';

dashboard.url(); // '/dashboard'
update(); // { url: '/settings/profile', method: 'patch' }
```

<a name="types"></a>
## Types

Laravel declares your application's types in `types.d.ts`, in namespaces named after their Go import paths. For example, `Post` in the `app/models` package is `app.models.Post`:

```ts
import type { app } from '@/wayfinder/types';

const post: app.models.Post = props.post;
```

Every type follows the JSON your application sends, as the framework's `encoding/json/v2` encoder writes it:

| In Go | In TypeScript |
| --- | --- |
| `json:"title"` | The field is named `title`. Without a tag, it keeps its Go name. |
| `json:"-"`, unexported fields | The field is left out. |
| `json:",omitzero"`, `json:",omitempty"` | The field is optional. |
| A pointer, such as `*string` | `string \| null`, unless the field is optional. |
| An embedded struct | Its fields are merged into the outer type. |
| Slices and maps | Arrays and `Record<string, ...>`. A `[]byte` is a `string`. |
| `time.Time`, `date.Date`, `numeric.Decimal`, `uuid.UUID` | `string` |
| A type with a `MarshalText` method | `string` |
| A type with a `MarshalJSON` method | `unknown`, since only your method knows its JSON. |

A type's documentation comment is written above it, with the file and line that declare it, so your editor shows them in your frontend too.

<a name="models"></a>
### Models

Each [model](models.md) your handlers query, with functions such as `model.Query`, `model.Find`, or `model.FromRoute`, gets a type. [Relationships](model-relationships.md) tagged `omitzero` are optional, since a model's JSON only includes a relationship once you've loaded it:

```go
type Post struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Body        *string    `json:"body"`
	Status      Status     `json:"status"`
	PublishedAt *time.Time `json:"published_at,omitzero"`
	Password    string     `json:"-"`

	Author *User `json:"author,omitzero" model:"belongs_to"`
}
```

```ts
export type Post = { id: number, title: string, body: string | null, status: app.models.Status, published_at?: string, author?: app.models.User }
```

<a name="enums"></a>
### Enums

Each exported named string or number type with exported constants of that type is an enum. Laravel declares its values as a union in `types.d.ts`, and writes its constants to a file of their own, so your frontend can compare values without typing out strings:

```go
type Status string

const (
	Draft     Status = "draft"
	Published Status = "published"
)
```

```ts
import { Published } from '@/wayfinder/app/models/Status';

if (post.status === Published) {
    // ...
}
```

The file's default export holds every constant, so you may also write `Status.Published`. Constants of an `int` type, including ones that count with `iota`, become numbers.

<a name="form-input"></a>
### Form input

When a handler decodes its input with `r.Validate`, `r.Query`, `r.Bind`, or `r.JSON`, or their `Into` forms, Laravel types the input as the handler's `Request`. A field is optional unless the input's `Rules` method gives it `rule.Required`, and `validation.Sometimes` fields are always optional:

```go
type StorePost struct {
	Title string  `json:"title"`
	Body  *string `json:"body"`
}

func (f *StorePost) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Title, rule.Required))
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[StorePost]()

	// ...
}
```

You may pass the type to Inertia's `useForm`:

```ts
import { useForm } from '@inertiajs/react';
import { store } from '@/wayfinder/app/handlers/posts';
import type { app } from '@/wayfinder/types';

const form = useForm<app.handlers.posts.Store.Request>({ title: '' });

form.submit(store());
```

A handler that decodes no input has a `Request` of `Record<string, unknown>`.

<a name="inertia-pages-and-shared-data"></a>
### Inertia pages and shared data

Each [Inertia page](inertia.md#rendering-pages) a handler renders gets a type in the `Inertia.Pages` namespace, named after its component, and the handler gets a `Response` that names it. Props passed as an `inertia.Props` literal, or as a page struct to `inertia.RenderPage`, get their types. Deferred and optional props are optional:

```go
return inertia.Render("Posts/Show", inertia.Props{
	"post":    post,
	"related": inertia.Defer(relatedPosts),
})
```

```ts
import type { Inertia } from '@/wayfinder/types';

export default function Show({ post, related }: Inertia.Pages.Posts.Show) {
    // ...
}
```

When `WAYFINDER_GENERATE_INERTIA_COMPONENT` is `true`, a route's definition also names the component its handler renders, and each function gets a `withComponent` variant that adds it:

```ts
import { show } from '@/wayfinder/app/handlers/posts';

show.withComponent(post); // { url: '/posts/1', method: 'get', component: 'Posts/Show' }
```

A handler that renders one of several components takes the component as its first argument.

The props your Inertia middleware's `Share` function returns are `Inertia.SharedData`, which every page's type includes. Laravel also declares them in `inertia-config.d.ts`, so Inertia's `usePage().props` knows them on any page.

<a name="other-types"></a>
### Other types

Your frontend may receive data Laravel doesn't find on its own, such as a struct a handler sends with `web.JSON`. To declare it, add a `//wayfinder:type` comment to the type:

```go
// DashboardStats are the numbers the dashboard shows.
//
//wayfinder:type
type DashboardStats struct {
	Posts  int `json:"posts"`
	Drafts int `json:"drafts"`
}
```

<a name="broadcasting"></a>
## Broadcasting

Each channel your [channel routes](broadcasting.md) authorize gets a function in `broadcast-channels.ts` that builds its name, and the `BroadcastChannel` type lists every name:

```go
channel.Private("orders.{order}", func(r *web.Request) (bool, error) {
	// ...
})
```

```ts
import { BroadcastChannels } from '@/wayfinder/broadcast-channels';

echo.private(BroadcastChannels.orders(order.id));
```

Each event with a `BroadcastOn` method is listed in `broadcast-events.ts` by the name Echo listens for, and its payload gets a type in `types.d.ts`. When your `package.json` depends on `@laravel/echo-react` or `@laravel/echo-vue`, Laravel also writes `echo-broadcast-events.d.ts`, which types each event's payload for Echo's hooks.

<a name="environment-variables"></a>
## Environment variables

Vite gives your frontend the variables in your `.env` file that begin with `VITE_`, on `import.meta.env`. Laravel declares each of them in `vite-env.d.ts`, so your editor completes their names:

```ini
VITE_APP_NAME="${APP_NAME}"
VITE_REVERB_PORT=8080
```

```ts
/// <reference types="vite/client" />

interface ImportMetaEnv {
    readonly VITE_APP_NAME: string
    readonly VITE_REVERB_PORT: number
}
```

Laravel reads the names from your `.env` file, then adds those that only your `.env.example` file lists, so a build server without a `.env` file still declares every variable. A variable's type follows its value: a number is a `number`, and an empty value is `null`.

<a name="leaving-things-out"></a>
## Leaving things out

Some handlers aren't meant for your frontend, such as a webhook that only Stripe calls. To leave a handler out, add a `//wayfinder:ignore` comment to it:

```go
//wayfinder:ignore
func Stripe(r *web.Request) *web.Response {
	// ...
}
```

You may leave out a type, a field, or an enum's constant the same way. Types that refer to an ignored type have `unknown` in its place:

```go
type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`

	//wayfinder:ignore
	IsAdmin bool `json:"is_admin"`
}
```

> [!WARNING]
> `//wayfinder:ignore` doesn't stop a value from reaching the browser. To keep a value on the server, tag the field `json:"-"`, which leaves it out of both your JSON and your TypeScript.

<a name="renaming-types"></a>
## Renaming types

Two types with the same TypeScript name in one package would clash. When they do, `wayfinder:generate` fails and names them. Give one of them another name with a `//wayfinder:rename` comment:

```go
// Post is a post, as a list shows it.
//
//wayfinder:rename PostSummary
type Post struct {
	Title string `json:"title"`
}
```

This only changes the type's name in TypeScript. A type may not take the name `Record` or `File` when its namespace uses TypeScript's own type of that name.

<a name="deploying"></a>
## Deploying

Your frontend imports the generated files, so they need to exist before `npm run build`. If you don't commit them, generate them before you build your frontend:

```shell
go run . wayfinder:generate
npm run build
go build -o app .
```

Generating doesn't connect to your database or any other service, so this works on any build server. If you commit the files instead, run `wayfinder:generate --check` in your CI, so a stale file fails your build rather than your deploy.

<a name="differences-from-php-wayfinder"></a>
## Differences from PHP Wayfinder

For an equivalent route list, the route functions and the helper match PHP Wayfinder's, apart from their `@see` comments. The other differences follow from Go:

- `@see` comments name the Go handler or type and its file and line, such as `app/handlers/posts.Show` and `handlers/posts/posts.go:12`.
- Files and namespaces follow Go import paths instead of PHP namespaces.
- Types follow your Go types' JSON instead of your database columns and Eloquent casts, so a model's type doesn't change when its table does.
- Laravel only reads your application's own source. A value whose type comes from another module, such as a constant from a package you import, is `unknown`.
- Laravel only removes files that begin with its comment, and fails rather than replace a file it didn't write.
- Laravel for Go has no URL defaults, so the generated `setUrlDefaults` and `addUrlDefault` helpers only apply the defaults you set in TypeScript.
