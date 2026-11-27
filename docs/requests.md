# Requests

- [Introduction](#introduction)
- [Typed, validated input](#typed-validated-input)
- [Accessing the request](#accessing-the-request)
- [Request path, host, and method](#request-path-host-and-method)
- [Request headers](#request-headers)
- [Content negotiation](#content-negotiation)
- [Cookies](#cookies)
- [Input](#input)
    - [Retrieving input](#retrieving-input)
    - [Determining if input is present](#determining-if-input-is-present)
    - [Typed input values](#typed-input-values)
    - [Binding input to a struct](#binding-input-to-a-struct)
    - [The raw body and JSON lists](#the-raw-body)
    - [Old input](#old-input)
- [Files](#files)
    - [Retrieving uploaded files](#retrieving-uploaded-files)
    - [File names, types, and extensions](#file-names-types-and-extensions)
    - [Keeping uploaded files](#keeping-uploaded-files)
- [Input in middleware](#input-in-middleware)
    - [Changing input](#changing-input)
    - [Transforming input](#transforming-input)

<a name="introduction"></a>
## Introduction

Laravel's `web.Request` lets you work with the HTTP request your application is currently handling. Through it, you may read the request's URL, headers, and cookies, as well as the input and files the client submitted. For example, a sign-up form's handler might read the name and email address the user typed, and an API endpoint might read the JSON its client sent.

For most forms and API endpoints, you won't need to read fields one at a time. Instead, you may describe the input you expect as a struct, and Laravel fills the struct and validates the input for you.

<a name="typed-validated-input"></a>
## Typed, validated input

To receive a form's input as a type of your own, describe the fields in a struct with `json` tags, give the struct a `Rules` method, and call `r.Validate` in your handler. For example, this handler receives a new user's name and email address:

```go
package users

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type NewUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (NewUser) Rules() validation.Rules {
	return validation.Rules{
		"name":  {rule.Required, rule.Max(100)},
		"email": {rule.Required, rule.Email},
	}
}

func Store(r *web.Request) *web.Response {
	user, err := r.Validate[NewUser]()
	if err != nil {
		return web.Fail(err)
	}

	// Store the user...

	return web.RedirectRoute("users.index")
}
```

When the input passes its rules, `Validate` fills the struct and your handler carries on. Otherwise, pass the error to `web.Fail` as it is. Laravel redirects a browser back to the form with the errors and the input the user typed, and gives an API client a `422` JSON response that lists the errors. To learn more about the rules you may use, check out the [validation guide](validation.md).

<a name="accessing-the-request"></a>
## Accessing the request

Sometimes a handler needs more than a form's fields, such as a header, a cookie, or input that no struct describes. Every [handler](handlers.md) and [middleware](middleware.md) receives the current request as its first argument, so you read these values from `r`:

```go
package users

import (
	"net/http"

	"go.laravel.com/web"
)

func Store(r *web.Request) *web.Response {
	name := r.String("name")
	if name == "" {
		return web.Abort(http.StatusUnprocessableEntity)
	}

	// Store the user...

	return web.RedirectRoute("users.index")
}
```

Laravel reads the request's body before your handler runs, so JSON and form input are ready to use. A `web.Request` embeds Go's `*http.Request`, so the fields and methods you know from `net/http` keep their usual names, such as `r.Method`, `r.URL`, `r.Header`, and `r.PathValue`. If a library takes a standard request, you may pass it `r.Request`.

The request is also a `context.Context`. When you run a query, call the cache, or call a function of your own that takes a `ctx`, pass `r` itself.

<a name="request-path-host-and-method"></a>
## Request path, host, and method

Your handlers will often need to know where a request was sent. For example, you might highlight the current page in your navigation based on the request's path, or build a link from its full URL. The path and the method are fields of the standard request, and the request provides several methods for reading its URL and host:

```go
import "net/http"

r.URL.Path     // "/users/1"
r.FullURL()    // "https://example.com/users/1?tab=posts"
r.Root()       // "https://example.com"
r.Host         // "example.com", with the port when the URL has one
r.Hostname()   // "example.com", without the port
r.IsSecure()   // Whether it was made over HTTPS
r.IP()         // The client's IP address, such as "203.0.113.5"

if r.Method == http.MethodPost {
	// ...
}
```

To check whether the path matches a pattern, use `r.Is`. A `*` matches any part of the path, so `admin/*` matches `/admin/users` and `/admin/users/1`. If you pass several patterns, `r.Is` returns `true` when the path matches any of them:

```go
if r.Is("admin/*") {
	// ...
}
```

If your application runs behind a load balancer, `r.IP`, `r.Host`, and `r.IsSecure` describe the load balancer's request to your application, not the client's original request. Once you [trust the load balancer as a proxy](middleware.md#trusting-proxies), they describe the client's request instead.

Sometimes you'll want to link to the current page with a different query string, such as for sorting a list or moving between pages. Use `r.FullURLWithQuery` to add or replace query parameters, and `r.FullURLWithoutQuery` to remove them. For example, on `https://example.com/users?page=2`:

```go
import "net/url"

r.FullURLWithQuery(url.Values{"sort": {"name"}}) // "https://example.com/users?page=2&sort=name"
r.FullURLWithoutQuery("page")                    // "https://example.com/users"
```

To read a route parameter, such as the `{user}` in `/users/{user}`, use `r.PathValue` or `r.PathInt`. To learn more about route parameters, or about checking which route matched the request with `r.RouteIs`, check out the routing guide's sections on [route parameters](routing.md#route-parameters) and [accessing the current route](routing.md#accessing-the-current-route).

<a name="request-headers"></a>
## Request headers

To read a header the client sent, such as the `User-Agent` of the browser that made the request, use the standard `r.Header.Get`. It returns `""` when the client didn't send the header. If your API authenticates clients with tokens, `r.BearerToken` reads the token from an `Authorization: Bearer` header, and also returns `""` when there is none:

```go
agent := r.Header.Get("User-Agent")

token := r.BearerToken()
```

Sometimes you'll need every header the client sent, such as to log what a webhook provider sends you while you set up its integration. `r.Header` is a standard `http.Header`, a map from each header's name to its values, so you may loop over it:

```go
import "log/slog"

for name, values := range r.Header {
	slog.InfoContext(r, "Webhook header.", "header", name, "values", values)
}
```

A client may send several values for one header name, such as an `Accept` header sent more than once. `r.Header.Get` returns only the first value. To read all of them, use `r.Header.Values`:

```go
for _, value := range r.Header.Values("Accept") {
	// ...
}
```

<a name="content-negotiation"></a>
## Content negotiation

Sometimes one URL serves several kinds of clients, such as a browser that wants an HTML page and a script that wants JSON. Each client lists the types of response it can handle in its `Accept` header, and the request offers a few methods for reading that list.

To check whether the client accepts a type at all, use `r.Accepts`. For example, before you offer a CSV export of a report, you might check that the client can receive CSV:

```go
if r.Accepts("text/csv") {
	// Offer the CSV export...
}
```

To respond in whichever format the client prefers, pass the types you offer to `r.Prefers`. It follows the order and quality values in the client's `Accept` header, and returns `""` when the client accepts none of your types. A request without an `Accept` header prefers the first type you list. For example, this handler serves a documentation page as Markdown to AI agents that ask for Markdown, and as HTML to browsers:

```go
package docs

import "go.laravel.com/web"

func Show(r *web.Request) *web.Response {
	markdown := "# Installation\n\nRun `laravel new example-app`."

	if r.Prefers("text/html", "text/markdown") == "text/markdown" {
		return web.Text(markdown).WithHeader("Content-Type", "text/markdown")
	}

	return web.View("docs.page", map[string]any{"markdown": markdown})
}
```

If you only need to know whether to answer with JSON, use `r.ExpectsJSON`. It returns `true` for every request to a route in `routes/api.go`, even when an API client such as `curl` sends no `Accept` header, and for any request whose `Accept` header prefers JSON. Laravel makes the same check when it decides whether to render an error as JSON, so use `ExpectsJSON` for a handler that you register in both `routes/web.go` and `routes/api.go`. For example, this handler returns the posts as JSON to API clients, and as a page to everyone else:

```go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Index(r *web.Request) *web.Response {
	posts, err := model.Query[models.Post]().Get(r)
	if err != nil {
		return web.Fail(err)
	}

	if r.ExpectsJSON() {
		return web.JSON(posts)
	}

	return web.View("posts.index", posts)
}
```

Browsers and some frontend libraries, including Inertia, can load a page before the user clicks a link to it, so the page appears instantly when they do. These requests carry a `Sec-Purpose: prefetch` or `Purpose: prefetch` header, and `r.IsPrefetch` returns `true` for them. The user may never see a prefetched page, so skip side effects such as counting a page view:

```go
if !r.IsPrefetch() {
	// Count the page view...
}
```

<a name="cookies"></a>
## Cookies

To read a cookie's value, such as the color theme a user picked, use `r.CookieValue`. It returns `""` when the browser didn't send the cookie, so you may pair it with `cmp.Or` for a default:

```go
theme := cmp.Or(r.CookieValue("theme"), "light")
```

To inspect the `*http.Cookie` itself or tell an empty cookie from a missing one, use `r.Cookie`, which returns `http.ErrNoCookie` when the browser didn't send the cookie:

```go
if c, err := r.Cookie("theme"); err == nil {
	// ...
}
```

On routes in the `web` middleware group, Laravel encrypts your cookies, so `r.CookieValue` and `c.Value` hold the decrypted value. If the browser changed the cookie's value, `r.CookieValue` returns `""` and `r.Cookie` returns `http.ErrNoCookie` as if the browser hadn't sent it. To learn more about setting and deleting cookies, check out the cookies guide's section on [sending cookies](cookies.md#sending-cookies).

<a name="input"></a>
## Input

<a name="retrieving-input"></a>
### Retrieving input

A request's input combines the query string with the fields of a JSON, URL-encoded, or `multipart/form-data` body. So you read input with the same methods, whichever HTTP method or content type the client used. Use `r.All` to retrieve every field, or `r.Input` to retrieve one:

```go
input := r.All()        // map[string]any
name := r.Input("name") // any
```

To reach nested input, use "dot" notation. For example, `user.name` reads the `name` field inside a JSON body's `user` object, or a form field named `user[name]`, and `tags.0` reads the first value of a form's `tags[]` fields:

```go
name := r.Input("user.name")

firstTag := r.Input("tags.0")
```

To read only the query string, ignoring the body, use `r.Query`. It takes "dot" notation too, and returns `""` when the query string doesn't have the key:

```go
search := r.Query("search")
```

To retrieve some of the input's top-level fields, use `r.Only` to keep the fields you list, or `r.Except` to drop them. Both return a new map:

```go
credentials := r.Only("email", "password")

everythingElse := r.Except("password")
```

Laravel's default middleware trim whitespace from every string of input except passwords, and turn empty strings into `nil`, so a field the user left blank reads as missing. They do this for the query string and the body alike. To learn more about turning either one off or exempting a field, check out the middleware guide's section on [customizing the defaults](middleware.md#customizing-the-defaults).

<a name="determining-if-input-is-present"></a>
### Determining if input is present

To check whether the client sent a field, use `r.Has`. It returns `true` even when the field's value is empty. To also require a value, use `r.Filled`, which returns `false` for a field that's `nil`, blank, or an empty list:

```go
if r.Has("name") {
	// ...
}

if r.Filled("name") {
	// ...
}
```

If you pass several fields to `r.Has`, it returns `true` only when the client sent all of them. To check whether the client sent any of several fields, use `r.HasAny`. To check whether a field is absent, use `r.Missing`:

```go
if r.HasAny("name", "email") {
	// ...
}

if r.Missing("name") {
	// ...
}
```

<a name="typed-input-values"></a>
### Typed input values

`r.Input` returns an `any`, which holds a string for a form or query string field, such as `"42"` for a number, and the value's JSON type for a field of a JSON body. These methods retrieve a value as the type you want, and parse text from forms and the query string. Each returns the type's zero value when the field is missing or can't be read as that type:

```go
name := r.String("name")         // string
age := r.Int("age")              // int
price := r.Float("max_price")    // float64
subscribe := r.Bool("subscribe") // bool
```

The `r.Bool` method is especially useful for checkboxes. A checked checkbox usually sends a value such as `"on"`, and an unchecked checkbox sends nothing at all. So `r.Bool` returns `true` for `true`, `1`, `"1"`, `"true"`, `"on"`, and `"yes"`, and `false` for any other value, including a missing field.

If you'd like a default for a missing field, use Go's `cmp.Or`, which returns the first of its arguments that isn't the zero value:

```go
import "cmp"

perPage := cmp.Or(r.Int("per_page"), 15)
```

For any other type, such as a date or a list, [bind the input to a struct](#binding-input-to-a-struct).

<a name="binding-input-to-a-struct"></a>
### Binding input to a struct

When a handler needs several fields but no validation rules, you may fill a struct of your own with `r.Bind`. It matches fields by their `json` tags and reads the same input as the other methods, so one struct works for a form, a JSON body, and a query string. Unlike `r.Validate`, `r.Bind` only decodes the input into your struct, without checking any rules:

```go
package users

import "go.laravel.com/web"

type newUser struct {
	Name      string   `json:"name"`
	Email     string   `json:"email"`
	Roles     []string `json:"roles"`
	Subscribe bool     `json:"subscribe"`
}

func Store(r *web.Request) *web.Response {
	input, err := r.Bind[newUser]()
	if err != nil {
		return web.Fail(err)
	}

	// Store the user...

	return web.RedirectRoute("users.index")
}
```

`r.Bind` reads form text as whatever type the field asks for. For example, `age=42` fills an `int`, and a checked checkbox's `on` fills a `bool` with `true`. Nested form fields fill nested structs and slices, so `address[city]` fills the `City` field of an `Address` struct, and `items[0][sku]` fills the `SKU` of the first item in an `Items` slice. If the request doesn't send a field, the struct's field keeps its zero value. If you need to bind into an already-populated struct, call `r.BindInto(&input)`.

If a value doesn't fit the field's type, such as `age=abc`, `r.Bind` returns an [invalid input](errors.md#invalid-input) error that names every wrong field with a message such as "The age field must be an integer." Pass the error to `web.Fail` as it is, and Laravel responds as it does to failed validation: it redirects a browser back to the form, and gives other clients a `422` response.

To check input against rules, such as a required field or a maximum length, use [`r.Validate`](#typed-validated-input) instead. To learn more about changing a message, or giving a field a friendlier name, check out the validation guide's section on [custom messages and labels](validation.md#custom-messages-and-labels).

<a name="the-raw-body"></a>
### The raw body and JSON lists

Input is always a map of fields. So a JSON body that's a list or a single value, such as `[{"sku": "A-1", "quantity": 2}]`, gives the request no input. To decode the whole body into any type, call `r.JSON[T]()`, which returns a `400` error for empty or malformed JSON and leaves `r.Body` readable again (use `r.JSONInto(&dst)` to decode into an existing value):

```go
package orders

import (
	"fmt"

	"go.laravel.com/web"
)

type item struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
}

func Import(r *web.Request) *web.Response {
	items, err := r.JSON[[]item]()
	if err != nil {
		return web.Fail(err)
	}

	// Import the items...

	return web.Text(fmt.Sprintf("Imported %d items", len(items)))
}
```

Sometimes you need the exact bytes the client sent, such as to verify the signature on a webhook from Stripe. Laravel reads a form or JSON body before your handler runs, but leaves the body's bytes in place, so you may read `r.Body` as you would in any Go program. It holds the body exactly as the client sent it, before Laravel trims any whitespace. For a JSON body, that's the JSON text, such as `{"name":"  Taylor  "}`. For a URL-encoded form, it's the encoded text, such as `name=++Taylor++`. For a `multipart/form-data` body, `r.Body` is empty, because Laravel saves uploaded files to disk as it reads the body rather than keeping the body in memory:

```go
import "io"

payload, err := io.ReadAll(r.Body)
if err != nil {
	return web.Fail(err)
}

signature := r.Header.Get("Stripe-Signature")

// Verify the signature against the payload...
```

<a name="old-input"></a>
### Old input

When a form fails validation, Laravel flashes the form's input to the [session](session.md#flash-data), so you can fill the form back in with what the user typed. Your views usually read this old input with `old`. To learn more, check out the templates guide's section on [validation errors and old input](templates.md#validation-errors-and-old-input).

If you'd like to read old input in a handler instead, use the session's `OldInput` method. It returns the field's value and whether the old input had the field:

```go
email, ok := r.Session().OldInput("email")
```

To flash input yourself, such as after a check of your own fails, redirect back with the request's input. Laravel never keeps the `password`, `password_confirmation`, and `current_password` fields in old input, so you may flash the whole input:

```go
return web.Back().WithInput(r.All())
```

> [!NOTE]
> If your application uses [Inertia](inertia.md), you don't need old input. Inertia forms keep the user's input in the browser.

<a name="files"></a>
## Files

<a name="retrieving-uploaded-files"></a>
### Retrieving uploaded files

When a user uploads an avatar or attaches photos to a post, the files arrive in a `multipart/form-data` body, so the form needs `enctype="multipart/form-data"`. You read the form's other fields as ordinary input. To retrieve an uploaded file, use `r.File`, which returns a `*web.Upload`, or `nil` when the request has no file under that name:

```go
package avatars

import "go.laravel.com/web"

func Update(r *web.Request) *web.Response {
	if avatar := r.File("avatar"); avatar != nil {
		// ...
	}

	return web.Back()
}
```

You may check whether the user uploaded a file with `r.HasFile`. If the user didn't choose a file before submitting the form, `r.HasFile` returns `false`:

```go
if r.HasFile("avatar") {
	// ...
}
```

For a field that uploads several files, such as `<input type="file" name="photos[]" multiple>`, use `r.Files` to retrieve all of them at once:

```go
for _, photo := range r.Files("photos") {
	// ...
}
```

To check a file's type and size before you use it, declare it as a `*web.Upload` field of a [validated struct](validation.md#files).

By default, a form with uploads may be up to 16 MiB, and may upload at most 20 files. If a route accepts larger files, raise its limit with `Limits`, such as `.Limits(web.Limits{Uploads: 100 << 20})` for 100 MiB. To allow more files, set the `SERVER_MAX_FILE_UPLOADS` environment variable. A form over either limit gets a `413` response before your handler runs. To learn more, check out the routing guide's section on [request limits](routing.md#request-limits).

<a name="file-names-types-and-extensions"></a>
### File names, types, and extensions

A `*web.Upload` tells you about the file the user uploaded, such as its size and type:

```go
avatar.Name          // "Taylor's photo.PNG"
avatar.Size          // In bytes
avatar.ContentType() // "image/png"
avatar.Extension()   // "png"
```

Laravel determines `ContentType` and `Extension` by reading the file's own bytes, not by trusting the name the user gave it. So decide what to accept from `ContentType`. When Laravel can't recognize a file's type, `ContentType` returns `application/octet-stream` and `Extension` returns `""`.

> [!WARNING]
> `Name` is the name the user's browser sent, with any directory removed. Never trust it to decide what a file is, and never use it as a path.

Sometimes you'll want to read an uploaded file's contents yourself, such as to import the contacts in a CSV file. Laravel saves each upload to a temporary file, and `Open` opens that file for reading. For example, this handler reads an uploaded CSV file one row at a time, so even a large file never sits in memory all at once, and adds each row to a `contacts` table:

```go
package contacts

import (
	"encoding/csv"
	"errors"
	"io"
	"net/http"

	"go.laravel.com/db"
	"go.laravel.com/web"
)

func Import(r *web.Request) *web.Response {
	upload := r.File("contacts")
	if upload == nil {
		return web.Abortf(http.StatusUnprocessableEntity, "Choose a CSV file to import.")
	}

	file, err := upload.Open()
	if err != nil {
		return web.Fail(err)
	}
	defer file.Close()

	rows := csv.NewReader(file)
	rows.FieldsPerRecord = 2

	for {
		row, err := rows.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return web.Abortf(
				http.StatusUnprocessableEntity,
				"Each row needs a name and an email address.",
			)
		}

		contact := db.Values{"name": row[0], "email": row[1]}
		if err := db.Table("contacts").Insert(r, contact); err != nil {
			return web.Fail(err)
		}
	}

	return web.Back()
}
```

If a library reads the file itself, such as an image processor that takes a file name, pass it `Path`, which returns where the temporary file is:

```go
path := upload.Path()
```

<a name="keeping-uploaded-files"></a>
### Keeping uploaded files

Laravel saves each upload in a temporary file, and deletes it once the response has been sent. To keep an upload, store it on one of your [storage disks](filesystem.md) with `Store` before your handler returns. Pass the request, the disk, and the directory to store the file in, and Laravel gives the file a unique, randomly generated name with the right extension:

```go
import "go.laravel.com/storage"

path, err := avatar.Store(r, storage.Use("public"), "avatars")
```

`Store` returns the file's path on the disk, which you may save in your database to find the file again later.

If you'd like to choose the file's name yourself, use `StoreAs` and pass the name after the directory:

```go
path, err := avatar.StoreAs(r, storage.Use("public"), "avatars", "profile.png")
```

To learn more about storing uploads, such as validating an upload first, check out the file storage guide's section on [file uploads](filesystem.md#file-uploads).

<a name="input-in-middleware"></a>
## Input in middleware

[Middleware](middleware.md) receive the request too, and read input with the same methods as handlers. The first method that reads input also reads the body, so a middleware sees the fields of a form or JSON body as a handler does. For example, this middleware logs the email address of every login attempt:

```go
package auth

import (
	"log/slog"

	"go.laravel.com/web"
)

type LogLoginAttempts struct{}

func (LogLoginAttempts) Handle(r *web.Request, next web.Next) *web.Response {
	slog.InfoContext(r, "Login attempt.", "email", r.String("email"))

	return next(r)
}
```

Read body input only in middleware you attach to routes or groups. A [global middleware](middleware.md#global-middleware) runs before Laravel applies the route's [request limits](routing.md#request-limits), so reading input there would hold every route to the default limits. To change input in a global middleware, use [`r.Transform`](#transforming-input), which waits until something reads the body.

<a name="changing-input"></a>
### Changing input

A middleware may change the input that the rest of your application sees, such as to add a field that every handler behind it reads. Use `r.Merge` to add fields, which replaces any fields with the same names, or `r.Replace` to replace all of the input. Both read the body first, so the body can't undo your change:

```go
r.Merge(map[string]any{"source": "api"})

r.Replace(map[string]any{"source": "api"})
```

<a name="transforming-input"></a>
### Transforming input

Sometimes a middleware should change a field whenever it's read, without forcing the body to load. For that, use `r.Transform`. Laravel calls your function with each value's "dot" notation key and the value, and uses the value your function returns. It runs your function on the input the request has so far, and again on the body's fields once the request reads them. Laravel's own `TrimStrings` and `ConvertEmptyStrings` middleware work this way. For example, this middleware lowercases the `email` field:

```go
package input

import (
	"strings"

	"go.laravel.com/web"
)

type LowercaseEmails struct{}

func (LowercaseEmails) Handle(r *web.Request, next web.Next) *web.Response {
	r.Transform(func(key string, value any) any {
		if email, ok := value.(string); ok && key == "email" {
			return strings.ToLower(email)
		}

		return value
	})

	return next(r)
}
```
