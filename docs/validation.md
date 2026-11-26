# Validation

- [Introduction](#introduction)
- [Validation quickstart](#validation-quickstart)
    - [Defining the input](#defining-the-input)
    - [Handling the request](#handling-the-request)
    - [Optional fields](#optional-fields)
    - [Fields a request may leave out](#fields-a-request-may-leave-out)
    - [Stopping on a field's first failure](#bail)
    - [Validation responses](#validation-responses)
- [Displaying errors and old input](#errors-and-old-input)
    - [Pages with several forms](#pages-with-several-forms)
- [Authorization and rules from the request](#request-hooks)
    - [Authorizing the request](#authorizing-the-request)
    - [Adding rules from the request](#adding-rules-from-the-request)
- [Validating in a handler](#validating-in-a-handler)
    - [Adding rules in the handler](#adding-rules-in-the-handler)
    - [Adding errors after validation](#adding-errors-after-validation)
- [Filters that ignore bad values](#lenient-input)
- [Available rules](#rules)
    - [Text and choices](#text-and-choices)
    - [Sizes and numbers](#sizes-and-numbers)
    - [Dates and times](#dates-and-times)
    - [Formats](#formats)
    - [Presence and acceptance](#presence-and-acceptance)
    - [Database records](#database-records)
    - [Current password](#current-password)
    - [Files](#files)
- [Conditional rules](#conditional-rules)
- [Nested objects](#nested-objects)
    - [Rules on a nested struct](#rules-on-a-nested-struct)
- [Validating lists](#validating-lists)
    - [Contains and distinct](#contains-and-distinct)
- [Custom messages and labels](#custom-messages-and-labels)
- [Custom rules](#custom-rules)
    - [Querying the database](#querying-the-database)
    - [Validating data without a request](#validating-data-without-a-request)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Validation lets you check the input your application receives before you use it. For example, a sign-up form should arrive with an email address, and an API client shouldn't be able to order `-3` of a product. With Laravel, you describe the input you expect as a Go struct and give its fields rules. Your handler fills the struct from the request in one call, and only carries on once the input passes every rule. If it doesn't, Laravel redirects the user back to the form and shows them what needs fixing. An API client gets a JSON response that lists the errors instead.

Laravel includes rules for text, numbers, dates, formats such as email addresses, files, and database records, and you may write rules of your own. To see how the pieces fit together, let's look at a complete example of validating a form.

<a name="validation-quickstart"></a>
## Validation quickstart

For example, say your application lets users write blog posts. In `routes/web.go`, one route shows the form for a new post, and another stores the post once the user submits the form:

```go
package routes

import (
	"go.laravel.com/config"
	"go.laravel.com/routing"

	"app/handlers/posts"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Get("/posts/create", posts.Create).Name("posts.create")
	route.Post("/posts", posts.Store).Name("posts.store")
}
```

<a name="defining-the-input"></a>
### Defining the input

Next, in the package that holds your post handlers, describe the form's input as a struct with `json` tags, as you would for [`r.Bind`](requests.md#binding-input-to-a-struct). Then give the struct a `Rules` method that returns each field's rules, keyed by the field's `json` name:

```go
package posts

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type StorePost struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (StorePost) Rules() validation.Rules {
	return validation.Rules{
		"title": {rule.Required, rule.Max(255), rule.Unique("posts", "title")},
		"body":  {rule.Required},
	}
}
```

Laravel checks each field's rules in the order you write them. To learn more about the rules you may use, check out the [available rules](#rules).

You don't need a rule for a field's Go type, because Laravel checks the type for you. A `string` field accepts only text, and an `int` field accepts only whole numbers. For example, `age=abc` fails with "The age field must be an integer.", and the field's other rules don't run.

If a rule's key names no field of the struct, such as a misspelled `"tilte"`, `Validate` panics the first time it validates the form, so your tests catch the typo before a visitor does.

<a name="handling-the-request"></a>
### Handling the request

Now call `r.Validate` with a pointer to the struct in your `Store` handler. `Validate` fills the struct from the request and checks the input against the rules. If the input fails, `Validate` returns an error that you pass to `web.Fail` as it is:

```go
package posts

import (
	"go.laravel.com/model"
	"go.laravel.com/web"

	"app/models"
)

func Store(r *web.Request) *web.Response {
	var form StorePost
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	post := models.Post{Title: form.Title, Body: form.Body}
	if err := model.Create(r, &post); err != nil {
		return web.Fail(err)
	}

	return web.RedirectRoute("posts.show", "post", post.ID)
}
```

The rest of your `Store` handler only runs when the input fits the struct and passes every rule. If it doesn't, `web.Fail` sends the user back to the form with the errors, and your handler never creates the post.

Copy each field you allow into the model yourself, as this handler does with `Title` and `Body`. The struct literal you write lists the only columns a request may set, so a user can't add `is_admin=1` to the form and change a column you never showed them. Don't validate input into the model struct itself, because then the request may set every field of the model. To learn more, check out the models guide's section on [taking values from a form](models.md#taking-values-from-a-form).

<a name="optional-fields"></a>
### Optional fields

If the user may leave a field empty, such as a post's excerpt, leave out `rule.Required`. Laravel's default `TrimStrings` and `ConvertEmptyStrings` [middleware](middleware.md) turn an empty text input into `null` before validation runs. If the user does fill in the field, the field's other rules still check the value:

```go
type StorePost struct {
	Title   string  `json:"title"`
	Excerpt *string `json:"excerpt"`
}

func (StorePost) Rules() validation.Rules {
	return validation.Rules{
		"title":   {rule.Required, rule.Max(255)},
		"excerpt": {rule.Max(500)},
	}
}
```

Ordinary rules, such as `Max` and `Date`, skip a field that's missing, blank, or `null`. Add `rule.Required` when an empty value should fail. If your handler needs to tell a field the user left empty from an empty string, declare the field as a pointer, as `Excerpt` is. The pointer is `nil` when the user left the field empty.

<a name="fields-a-request-may-leave-out"></a>
### Fields a request may leave out

A pointer can't tell a field the request left out from one it sent empty. An HTML form sends every field, so that's usually fine. A JSON `PATCH` request, or an Inertia form that sends only what changed, leaves out the fields the user didn't touch. There, a missing field typically means "keep the current value", and `null` means "clear it".

Declare those fields as `validation.Sometimes[T]`. When the request leaves a field out, its `Present` is `false`, and validation skips all of its rules, `rule.Required` included. When the request sends the field, `Present` is `true`, `Value` holds what it sent, and its rules run as usual:

```go
package profile

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type EditProfile struct {
	Name validation.Sometimes[string]  `json:"name"`
	Bio  validation.Sometimes[*string] `json:"bio"`
}

func (EditProfile) Rules() validation.Rules {
	return validation.Rules{
		"name": {rule.Required, rule.Max(255)},
		"bio":  {rule.Max(1000)},
	}
}

func Update(r *web.Request) *web.Response {
	var form EditProfile
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	changes := map[string]any{}
	if name, ok := form.Name.Get(); ok {
		changes["name"] = name
	}
	if bio, ok := form.Bio.Get(); ok {
		changes["bio"] = bio
	}

	// Save the changes...

	return web.Back()
}
```

| The request | `Name` | `Bio` |
| --- | --- | --- |
| Leaves out both fields | Not present | Not present |
| Sends `name` as `"Taylor"` | Present, `"Taylor"` | Not present |
| Sends `bio` as `null` or blank | Not present | Present, `nil` |
| Sends `name` as `null` or blank | Fails: "The name field is required." | Not present |

So `rule.Required` on a `Sometimes` field means "not empty, if sent". In the handler, `Get` returns the sent value and whether the request sent the field, so you only save the fields the user changed. When a `Sometimes` field holds a struct, a missing field also skips the rules of the fields inside the struct, so `"address.city": {rule.Required}` applies only when the request sends an `address`.

<a name="bail"></a>
### Stopping on a field's first failure

Sometimes you'll want to stop checking a field after its first failure, such as to skip a database query for a title that's already too long. To do so, put `rule.Bail` first in the field's rules. In this example, if the title is longer than 255 characters, the `Unique` rule never queries the database:

```go
"title": {rule.Bail, rule.Required, rule.Max(255), rule.Unique("posts", "title")},
```

`Bail` stops only its own field. Other fields keep validating, so the user still sees every field that needs fixing. When a [presence rule](#presence-and-acceptance) such as `rule.Required` fails, Laravel skips the rest of that field's rules even without `Bail`.

<a name="validation-responses"></a>
### Validation responses

When validation fails and you pass the error to `web.Fail`, Laravel responds based on the kind of request:

- A browser form on a route in the `web` group gets a redirect back to the previous page. The errors and the submitted input go in the session, so the form can [show them](#errors-and-old-input).
- An [Inertia](inertia.md#validation-errors) form gets the same redirect, and the page receives the errors in its `errors` prop.
- A request that [expects JSON](requests.md#content-negotiation), or a route in the `api` group, gets a `422 Unprocessable Content` with the errors as JSON.
- A browser request to a route without a session can't carry errors through a redirect, so it gets the `422` error page.

The JSON response has a `message` with the first error and a count of the rest, and an `errors` object with each field's messages. Nested fields use dots in their keys:

```json
{
    "message": "The title field is required. (and 1 more error)",
    "errors": {
        "title": ["The title field is required."],
        "author.name": ["The author.name field is required."]
    }
}
```

<a name="errors-and-old-input"></a>
## Displaying errors and old input

> [!NOTE]
> If your application uses [Inertia](inertia.md#validation-errors), your pages receive each field's first error in the `errors` prop, where Inertia's form helpers read them.

When a form fails validation and Laravel redirects the user back, the errors and the user's input are in the session for the next request. So your form's [view](views.md) can show each field's error next to the field, and fill the field back in with what the user typed. Use `error` to read a field's first error, and `old` to read the value the user submitted:

```html
<!-- resources/views/posts/create.html -->

<form method="POST" action="{{route "posts.store"}}">
    {{csrfField}}

    <label for="title">Title</label>
    <input id="title" name="title" value="{{old "title"}}">

    {{with error "title"}}<p class="error">{{.}}</p>{{end}}

    <button>Publish</button>
</form>
```

Views read the errors and old input from the session, so the handler that shows the form doesn't pass them to the view:

```go
func Create(r *web.Request) *web.Response {
	return web.View("posts.create", nil)
}
```

`old` takes a default value as its second argument, which an edit form uses for the record's current value, as in `{{old "title" .Post.Title}}`. The field shows that value until the user submits the form, and what the user typed after a failed submission.

Your views may also read every error with `errors`, in the order your form's struct declares the fields. For example, to list every message above the form, loop over the fields and their messages:

```html
{{with errors}}
    <ul class="errors">
        {{range .}}{{range .Messages}}<li>{{.}}</li>{{end}}{{end}}
    </ul>
{{end}}
```

To see a complete form that shows its errors, including select menus and checkboxes, check out the templates guide's section on [validation errors and old input](templates.md#validation-errors-and-old-input).

If you need the errors or old input in a handler, `r.Session().Errors("")` returns the errors, and `r.Session().OldInput("title")` returns a field's submitted value and whether the request sent it.

Old input never includes passwords or uploaded files, so the user enters those again. Laravel leaves out any field named `password`, `password_confirmation`, or `current_password`. To keep other fields out of the session, such as a card number, list them in [`DontFlash`](errors.md#keeping-input-out-of-old-input).

<a name="pages-with-several-forms"></a>
### Pages with several forms

When a page has two forms with the same field, such as a login form and a registration form that both have an `email` field, give each form's errors a bag of their own to keep them apart. Validate with `r.ValidateIn` and the bag's name:

```go
var form Login
if err := r.ValidateIn("login", &form); err != nil {
	return web.Fail(err)
}
```

In your view, pass the bag's name to `error` or `errors` to read that form's messages. Without a name, they read the default bag, where `r.Validate` puts its errors. When a page repeats one form per item (such as an inline edit form for each comment), include a hidden `_form` input with a unique name like `comment-42`; `r.Validate` automatically uses `_form` as the error bag and leaves it out of old input:

```html
{{with error "email" "login"}}<p class="error">{{.}}</p>{{end}}
```

Inertia pages receive a named bag's errors under its name, as in `errors.login.email`. JSON responses don't name the bag.

<a name="request-hooks"></a>
## Authorization and rules from the request

Sometimes a form needs more than fixed rules. For example, a form that renames a team should check that the user may rename it, and a rule might depend on who's asking. To keep that logic next to the form's rules, rather than in every handler that validates the form, give the form type an `Authorize` method, a `Rules` method that takes the request, or both.

`Validate` calls `Authorize` first, before it binds the input, and calls `Rules` once the input is bound. Say each `User` has an `IsAdmin` flag and an `IsPremium` plan. Only admins may rename their team, and premium teams get longer names:

```go
package teams

import (
	"go.laravel.com/auth"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type UpdateTeam struct {
	Name string `json:"name"`
}

func (UpdateTeam) Authorize(r *web.Request) error {
	user := r.User[models.User]()

	return auth.Allow(user != nil && user.IsAdmin)
}

func (UpdateTeam) Rules(r *web.Request) (validation.Rules, error) {
	limit := 50
	if user := r.User[models.User](); user != nil && user.IsPremium {
		limit = 255
	}

	return validation.Rules{
		"name": {rule.Required, rule.Max(limit)},
	}, nil
}

func Update(r *web.Request) *web.Response {
	var form UpdateTeam
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	// Only admins get here, with a name that fits their plan...

	return web.Back()
}
```

Both methods are optional, and a form has one `Rules` method, which takes the request or takes nothing. When `Rules` can't build the rules, such as when a query fails, it returns the error, and `Validate` returns that error too.

<a name="authorizing-the-request"></a>
### Authorizing the request

`Authorize` runs before validation. If it returns an error, `Validate` returns that error without validating the input, so a stranger who submits the form sees a `403` rather than validation errors. `auth.Allow(false)` fails with a `403` and the message "This action is unauthorized."

To tell the user why you rejected the request, return `auth.Deny` with your own message. For example, this form lets only a team's owner rename the team, finding the team from the route's `{team}` parameter:

```go
func (RenameTeam) Authorize(r *web.Request) error {
	team, err := model.FromRoute[models.Team](r, "team")
	if err != nil {
		return err
	}

	user := r.User[models.User]()
	if user == nil || user.ID != team.OwnerID {
		return auth.Deny("Only the team's owner can rename it.")
	}

	return nil
}
```

If any logged-in user may submit a form, such as a comment form, return `auth.Authenticated(r)`. A guest gets the same response as from the [`auth` middleware](authentication.md): a redirect to the login page, or a `401` for a request that expects JSON:

```go
func (StoreComment) Authorize(r *web.Request) error {
	return auth.Authenticated(r)
}
```

<a name="authorizing-with-a-policy"></a>
#### Authorizing with a policy

When a [policy](authorization.md) decides who may submit a form, return `auth.Authorize` with the policy's ability from `Authorize`. On a route such as `PUT /posts/{post}`, find the post, then check whether the current user may update it:

```go
func (UpdatePost) Authorize(r *web.Request) error {
	post, err := model.FromRoute[models.Post](r, "post")
	if err != nil {
		return err
	}

	return auth.Authorize(r, policies.UpdatePost(&post))
}
```

A denial gets the policy's response, such as a `403` with its message. To learn more, check out the authorization guide's section on [authorizing a form](authorization.md#authorizing-a-form).

<a name="adding-rules-from-the-request"></a>
### Adding rules from the request

Sometimes a rule needs a record that the URL names. For example, say customers order a product at `POST /products/{product}/orders`, and each `Product` has a `Stock` field. An order shouldn't ask for more than the product has in stock. To find the product in your `Rules` method, call `model.FromRoute` with the route parameter's name:

```go
package orders

import (
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type StoreOrder struct {
	Quantity int `json:"quantity"`
}

func (StoreOrder) Rules(r *web.Request) (validation.Rules, error) {
	product, err := model.FromRoute[models.Product](r, "product")
	if err != nil {
		return nil, err
	}

	return validation.Rules{
		"quantity": {rule.Required, rule.Min(1), rule.Max(product.Stock)},
	}, nil
}
```

If no product has the ID in the URL, the request gets a `404`.

`Rules` may also read the form's own fields, because `Validate` binds the input before it calls `Rules`. For example, an uptime monitor checks its target as a URL for an HTTP monitor, and as a host name for a ping monitor:

```go
type StoreMonitor struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

func (form StoreMonitor) Rules(r *web.Request) (validation.Rules, error) {
	target := rule.Regex(`^[A-Za-z0-9.-]+$`)
	if form.Kind == "http" {
		target = rule.URL
	}

	return validation.Rules{
		"kind":   {rule.Required, rule.In("http", "ping")},
		"target": {rule.Required, target},
	}, nil
}
```

<a name="validating-in-a-handler"></a>
## Validating in a handler

Most handlers pass a validation error to `web.Fail`. If you'd like to decide what happens when validation fails, look for a `*web.InputError` with `errors.AsType`. For example, a coupon form in a page's sidebar might send the shopper to their cart rather than back to the previous page. This handler flashes the errors and the input, then redirects to `/cart`:

```go
package coupons

import (
	"errors"

	"go.laravel.com/web"
)

func Apply(r *web.Request) *web.Response {
	var form ApplyCoupon
	err := r.Validate(&form)

	if invalid, ok := errors.AsType[*web.InputError](err); ok {
		r.Session().FlashErrors(invalid.Bag, invalid.Fields)

		return web.Redirect("/cart").WithInput(r.All())
	}
	if err != nil {
		return web.Fail(err)
	}

	// Apply the coupon...

	return web.Redirect("/cart")
}
```

An `InputError`'s `Fields` holds the field errors, and its `Bag` names the form's [bag](#pages-with-several-forms). Any other error means validation couldn't finish, such as a database outage during a [`Unique` rule](#database-records). Pass that error to `web.Fail`, so that Laravel reports it.

<a name="adding-rules-in-the-handler"></a>
### Adding rules in the handler

Sometimes a rule needs a value that only the handler has, such as the team the handler loaded. Give the form an unexported field for the value, and set the field before you call `Validate`. Binding the input leaves unexported fields alone, so `Rules` reads the value you set. For example, this form ignores the team's own row when it checks that the name is unique:

```go
package teams

import (
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type RenameTeam struct {
	Name string `json:"name"`
	team models.Team
}

func (form RenameTeam) Rules() validation.Rules {
	return validation.Rules{
		"name": {rule.Required, rule.Max(255), rule.Unique("teams", "name").Ignore(form.team.ID)},
	}
}

func Rename(r *web.Request) *web.Response {
	team, err := model.FromRoute[models.Team](r, "team")
	if err != nil {
		return web.Fail(err)
	}

	form := RenameTeam{team: team}
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	// Rename the team...

	return web.Back()
}
```

`Validate` still runs the form's `Authorize` method first. If validation fails, Laravel redirects a browser back to the form with the errors and the user's input, and gives an API client a `422` JSON response that lists the errors.

<a name="adding-errors-after-validation"></a>
### Adding errors after validation

Rules check one field at a time, so they can't express every piece of your application's business logic. For example, whether a hotel room is free depends on both of the dates a guest picked and on the bookings already in your database.

For checks like that, validate what the rules can, then do the rest in your handler. If the input fails your check, return `web.Invalid` with the field and its message. The user gets the same response as a failed validation: a redirect back to the form with the errors and the user's input, or a `422` JSON response for an API client:

```go
package bookings

import (
	"go.laravel.com/date"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type StoreBooking struct {
	RoomID   int64     `json:"room_id"`
	StartsOn date.Date `json:"starts_on"`
	EndsOn   date.Date `json:"ends_on"`
}

func (StoreBooking) Rules() validation.Rules {
	return validation.Rules{
		"room_id":   {rule.Required, rule.Exists("rooms", "id")},
		"starts_on": {rule.Required},
		"ends_on":   {rule.Required, rule.After("starts_on")},
	}
}

func Store(r *web.Request) *web.Response {
	var form StoreBooking
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	taken, err := model.Query[models.Booking]().
		Where("room_id", "=", form.RoomID).
		Where("starts_on", "<", form.EndsOn).
		Where("ends_on", ">", form.StartsOn).
		Exists(r)
	if err != nil {
		return web.Fail(err)
	}

	if taken {
		return web.Invalid("starts_on", "The room is already booked for some of those dates.")
	}

	// Store the booking...

	return web.RedirectRoute("bookings.index")
}
```

To add an error to a nested field, name the field by its path, with dots between its levels, such as `items.0.quantity`.

If you'd like to collect errors as you go, declare a `validation.Errors` and call `Add` with a field's path and a message for each problem you find. A field may get several messages. When you fail with the errors, Laravel redirects the user back to the form with every error you added, or gives an API client a `422` JSON response that lists them.

For example, this handler checks each item of an order against the stock of its product:

```go
func Store(r *web.Request) *web.Response {
	var form StoreOrder
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	var invalid validation.Errors
	for i, item := range form.Items {
		product, err := model.Find[models.Product](r, item.ProductID)
		if err != nil {
			return web.Fail(err)
		}

		if item.Quantity > product.Stock {
			invalid.Add(
				fmt.Sprintf("items.%d.quantity", i),
				fmt.Sprintf("Only %d are left in stock.", product.Stock),
			)
		}
	}

	if len(invalid) > 0 {
		return web.Fail(&web.InputError{Fields: invalid})
	}

	// Store the order...

	return web.RedirectRoute("orders.index")
}
```

If the page has [several forms](#pages-with-several-forms), set the error's `Bag` to the form's bag, as in `&web.InputError{Bag: "booking", Fields: invalid}`.

<a name="lenient-input"></a>
## Filters that ignore bad values

A list page often reads its filters from the query string, as in `/issues?priority=high&assignee=7`. Users bookmark and share those URLs, so a filter may arrive with a value that's no longer valid. Redirecting back doesn't help a user who opened a bookmark, because there's no previous page with a form to show the error on. It's better to drop the bad filter and show the list.

To do that, call `r.ValidateLenient` instead of `r.Validate`. `ValidateLenient` leaves each field that fails its rules or doesn't fit its type at its zero value, such as an unknown priority or `assignee=abc` for an `int64`, and binds the rest:

```go
package issues

import (
	"go.laravel.com/inertia"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type IssueFilters struct {
	Priority string                       `json:"priority"`
	Assignee int64                        `json:"assignee"`
	Search   validation.Sometimes[string] `json:"q,omitzero"`
	Labels   []int64                      `json:"labels"`
}

func (IssueFilters) Rules() validation.Rules {
	return validation.Rules{
		"priority": {rule.In("low", "high")},
		"q":        {rule.Max(100)},
	}
}

func Index(r *web.Request) *web.Response {
	var filters IssueFilters
	if err := r.ValidateLenient(&filters); err != nil {
		return web.Fail(err)
	}

	// Query the issues that match the filters...

	return inertia.Render("Issues/Index", inertia.Props{"filters": filters})
}
```

`/issues?priority=bogus&assignee=7` reaches the rest of the handler with `Priority` empty and `Assignee` set to `7`. A field fails as a whole, so `labels[]=1&labels[]=urgent` leaves `Labels` empty, and a `Sometimes` field that fails isn't present. `Authorize` still runs, so `ValidateLenient` returns its error as usual. Otherwise, `ValidateLenient` returns an error only when validation couldn't run, such as a [`Unique` rule](#database-records) whose query failed.

The handler passes the filters back to the page, so the page can show which ones are applied. A `Sometimes` field encodes to JSON as its value, and `omitzero` leaves `q` out of the page's props when the request didn't send it.

<a name="rules"></a>
## Available rules

The sections below list every rule Laravel includes, grouped by the kind of value each rule checks. The rules are in the `go.laravel.com/validation/rule` package. You call a rule that takes settings as a function, such as `rule.Max(100)`, and use a rule without settings as a value, such as `rule.Required`:

```go
func (StorePost) Rules() validation.Rules {
	return validation.Rules{
		"title":  {rule.Required, rule.Max(100)},
		"status": {rule.Required, rule.In("draft", "published")},
	}
}
```

Most rules skip a field that's missing, blank, or `null`, so add `rule.Required` to a field that must have a value.

<a name="text-and-choices"></a>
### Text and choices

| Rule | Passes when the value is |
| --- | --- |
| `Min(3)` | Text of at least 3 characters, for a `string` field |
| `Max(255)` | Text of at most 255 characters, for a `string` field |
| `In("draft", "published")` | One of the choices. A list passes when every item is one |
| `NotIn("admin", "root")` | None of the choices |
| `Confirmed` | The same as the `<name>_confirmation` field, such as `password_confirmation` |
| `Same("email")` | The same as another field |
| `Different("username")` | Different from another field |
| `Alpha` | Letters only, from any language, such as `José` |
| `AlphaNum` | Letters from any language, and numbers |
| `AlphaDash` | Letters from any language, numbers, dashes, and underscores |
| `ASCII` | ASCII characters only. Add it to `AlphaDash` for a username such as `jane_doe` |
| `Lowercase` | Already lowercase |
| `Uppercase` | Already uppercase |
| `StartsWith("+1", "+44")` | Starts with one of the prefixes |
| `EndsWith(".jpg", ".png")` | Ends with one of the suffixes |
| `DoesntStartWith("_")` | Starts with none of the prefixes |
| `DoesntEndWith(".exe")` | Ends with none of the suffixes |
| `Digits(4)` | Exactly 4 digits |
| `DigitsBetween(4, 6)` | Between 4 and 6 digits |
| `MinDigits(4)` | At least 4 digits |
| `MaxDigits(6)` | At most 6 digits |
| `String` | Text, for a field of type `any`. `string` fields have this rule already |

Lengths count characters, not bytes, and limits are inclusive.

`In` and `NotIn` also take the constants of an enum type, such as `rule.In(StatusDraft, StatusPublished)`. The rules compare each constant as a request would send it, so an `int` enum without a `MarshalText` method accepts `0` and `1`. If your choices are in a `[]string`, spread the slice into `In`, as in `rule.In(kinds...)`.

<a name="sizes-and-numbers"></a>
### Sizes and numbers

| Rule | Passes when the value is |
| --- | --- |
| `Min(1)` | At least 1 |
| `Max(100)` | At most 100 |
| `Between(1, 99)` | From 1 to 99, inclusive |
| `Size(12)` | Exactly 12 |
| `GT("minimum")` | Greater than another field |
| `GTE("minimum")` | Greater than or equal to another field |
| `LT("price")` | Less than another field |
| `LTE("price")` | Less than or equal to another field |
| `Decimal(2)` | A number with exactly 2 decimal places |
| `DecimalBetween(2, 4)` | A number with 2 to 4 decimal places |
| `MultipleOf(12)` | A multiple of 12 |
| `Numeric`, `Integer`, `Boolean` | A number, a whole number, or a boolean, for a field of type `any` or `string` |

The size rules, `Min`, `Max`, `Between`, `Size`, and the comparisons, measure a field by its Go type: characters for a `string`, the value for a number, items for a slice or map, and kilobytes for an upload. So `rule.Max(100)` on a title allows 100 characters, and on an `int` it allows up to 100. They accept numbers sent as text, such as a form's `"12"`. For example, this form accepts an order of 1 to 100 items, and an optional rating from 0 to 5:

```go
type StoreOrder struct {
	Quantity int      `json:"quantity"`
	Rating   *float64 `json:"rating"`
}

func (StoreOrder) Rules() validation.Rules {
	return validation.Rules{
		"quantity": {rule.Required, rule.Min(1), rule.Max(100)},
		"rating":   {rule.Between(0, 5)},
	}
}
```

<a name="comparing-numeric-fields"></a>
`GT`, `GTE`, `LT`, and `LTE` always name another field, never a literal number. Use `Min`, `Max`, or `Between` for a fixed limit. A comparison fails when the other field is missing, so add `rule.Required` to that field if clients must send it:

```go
type PriceRange struct {
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}

func (PriceRange) Rules() validation.Rules {
	return validation.Rules{
		"minimum": {rule.Required, rule.Min(0)},
		"maximum": {rule.Required, rule.GTE("minimum")},
	}
}
```

<a name="decimal-places-and-multiples"></a>
#### Decimal places and multiples

`Decimal` counts the decimal places the user wrote. With `rule.Decimal(2)`, `"12.50"` passes, while `"12"`, `"12.5"`, and `"12.500"` fail. `MultipleOf` divides exactly, without a float's rounding, so `rule.MultipleOf(0.01)` passes `"19.99"`. Add `rule.Min(0)` if a price can't be negative:

```go
package products

import (
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type StoreProduct struct {
	Price    numeric.Decimal `json:"price"`
	Quantity int             `json:"quantity"`
}

func (StoreProduct) Rules() validation.Rules {
	return validation.Rules{
		"price":    {rule.Required, rule.Decimal(2), rule.Min(0)},
		"quantity": {rule.Required, rule.MultipleOf(12)},
	}
}
```

For money and other exact amounts, declare the field as a `numeric.Decimal` rather than a `float64`. `Validate` reads form text and JSON numbers into a `numeric.Decimal` without rounding them, and a `float64` field receives an approximate value.

<a name="dates-and-times"></a>
### Dates and times

| Rule | Passes when the value is |
| --- | --- |
| `Date` | A real calendar date, such as `2024-02-29` |
| `DateTime` | A timestamp with seconds and a UTC offset, such as `2024-02-29T09:30:00Z` |
| `DateFormat("02/01/2006")` | Text in one of the layouts |
| `Timezone` | A time zone name, such as `America/Chicago` |
| `After("starts_on")` | After another field's date or time |
| `AfterOrEqual("starts_on")` | On or after another field's date or time |
| `Before("ends_on")` | Before another field's date or time |
| `BeforeOrEqual("ends_on")` | On or before another field's date or time |
| `DateEquals("starts_on")` | The same as another field's date or time |
| `AfterToday` | A date after today |
| `TodayOrAfter` | Today or a later date |
| `BeforeToday` | A date before today |
| `TodayOrBefore` | Today or an earlier date |

An HTML `<input type="date">` submits a date such as `2024-02-29`. Declare the field as a [`date.Date`](time.md#calendar-dates) from `go.laravel.com/date`, and Laravel checks that the value is a real calendar date, as the `Date` rule does. Your handler then receives a typed date:

```go
package bookings

import (
	"go.laravel.com/date"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type StoreBooking struct {
	StartsOn date.Date `json:"starts_on"`
	EndsOn   date.Date `json:"ends_on"`
}

func (StoreBooking) Rules() validation.Rules {
	return validation.Rules{
		"starts_on": {rule.Required, rule.TodayOrAfter},
		"ends_on":   {rule.Required, rule.AfterOrEqual("starts_on")},
	}
}
```

In this example, a guest may book a stay that starts today or later, and ends on or after the day it starts. Laravel compares dates with today's date in UTC, from the application's clock, so today may already be tomorrow for a user in another part of the world. A test may move today with the test client's [`TravelTo`](testing.md#time-travel).

`Timezone` accepts a name from the IANA time zone database, such as `America/Chicago` or `UTC`. Declare the field as a `string`, and pass it to `time.LoadLocation` when you'd like to show a time in the user's time zone. For example, `date.TodayIn(r, loc)` returns the current date in that zone. To learn more, check out the dates and time guide's section on [timezones](time.md#timezones).

<a name="date-times"></a>
#### Date-times

`DateTime` requires an RFC 3339 timestamp with seconds and a UTC offset, such as `2024-02-29T09:30:00Z` or `2024-02-29T09:30:00-05:00`. A `time.Time` field checks this format on its own, as the `DateTime` rule does, and your handler receives the moment in time the value describes. When a rule such as `After` compares two timestamps, it compares the moments they describe, not the clock times as written. For example, `2024-02-29T09:30:00-05:00` is after `2024-02-29T10:00:00Z`, because 9:30 in New York is 14:30 in UTC:

```go
type StoreAppointment struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

func (StoreAppointment) Rules() validation.Rules {
	return validation.Rules{
		"starts_at": {rule.Required},
		"ends_at":   {rule.Required, rule.After("starts_at")},
	}
}
```

> [!NOTE]
> An HTML `<input type="datetime-local">` submits a time without an offset, such as `2024-02-29T09:30`, so a `time.Time` field can't read it. Declare the field as a `string` with `rule.DateFormat("2006-01-02T15:04")`, and parse it in your handler with `time.ParseInLocation` and the time zone you choose.

<a name="date-formats"></a>
#### Date formats

The `Date` and `DateTime` rules accept only the standard formats that a browser's date inputs and most APIs send, such as `2024-02-29`. Sometimes dates arrive in another format, such as a birthday that users type as `29/02/2024` into a plain text input. For those fields, use `DateFormat` instead, with the layout you expect, written as for [`time.Parse`](https://pkg.go.dev/time#pkg-constants), such as `02/01/2006`. The text must be a real date in exactly that layout, so `02/01/2006` rejects both `29/02/2023` and `1/02/2024`.

Since the text isn't in a standard format, declare the field as a `string`, and parse it into a date after validation:

```go
package profile

import (
	"time"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type UpdateProfile struct {
	Birthday string `json:"birthday"`
}

func (UpdateProfile) Rules() validation.Rules {
	return validation.Rules{
		"birthday": {rule.Required, rule.DateFormat("02/01/2006")},
	}
}

func Update(r *web.Request) *web.Response {
	var form UpdateProfile
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	birthday, err := time.Parse("02/01/2006", form.Birthday)
	if err != nil {
		return web.Fail(err)
	}

	// Store the birthday...

	return web.Back()
}
```

The date comparison rules, such as `After` and `TodayOrAfter`, only understand the standard formats. So to compare a date that arrives in another format, parse it in your handler and compare it there.

<a name="formats"></a>
### Formats

| Rule | Passes when the value is |
| --- | --- |
| `Email` | An email address |
| `URL` | An `http` or `https` URL |
| `URLSchemes("https", "wss")` | A URL with one of the schemes |
| `UUID` | A UUID in its hyphenated form |
| `UUIDVersion(7)` | A UUID of version 7 |
| `ULID` | A ULID |
| `IP` | An IPv4 or IPv6 address |
| `IPv4` | An IPv4 address |
| `IPv6` | An IPv6 address |
| `MACAddress` | A MAC address |
| `HexColor` | A color such as `#1e90ff` |
| `JSON` | JSON text |
| `Base64` | Padded Base64 text |
| `Regex("^[A-Z]{3}$")` | Text that matches the pattern |
| `NotRegex("(?i)admin")` | Text that doesn't match the pattern |

For example, this form checks a contact's email address, an optional website, and a callback URL that must use HTTPS:

```go
type UpdateContact struct {
	Email    string `json:"email"`
	Website  string `json:"website"`
	Callback string `json:"callback"`
}

func (UpdateContact) Rules() validation.Rules {
	return validation.Rules{
		"email":    {rule.Required, rule.Email},
		"website":  {rule.URL},
		"callback": {rule.URLSchemes("https")},
	}
}
```

For an IP address, you may declare the field as a `netip.Addr` instead of using the `IP` rule. Laravel checks the value's format as the rule would, and shows the rule's error message when the format is wrong. Your handler then receives the parsed address.

<a name="regular-expressions"></a>
#### Regular expressions

Patterns use Go's [`regexp` syntax](https://pkg.go.dev/regexp/syntax), without `/` delimiters. A pattern matches anywhere in the text, so anchor it with `^` and `$` to match the whole value:

```go
"sku": {rule.Required, rule.Regex(`^[A-Z]{3}-[0-9]{4}$`)},
```

Go's `regexp` syntax doesn't support look-around or backreferences.

<a name="presence-and-acceptance"></a>
### Presence and acceptance

| Rule | Passes when the field is |
| --- | --- |
| `Required` | Present and not empty. `0` and `false` pass |
| `Filled` | Not empty, if it's present |
| `Present` | Present, even if empty |
| `Missing` | Absent. Even a `null` fails |
| `Prohibited` | Absent or empty |
| `Accepted` | `"yes"`, `"on"`, `"1"`, `1`, `true`, or `"true"` |
| `Declined` | `"no"`, `"off"`, `"0"`, `0`, `false`, or `"false"` |

An empty value is `null`, blank text, or an empty list. Unlike other rules, these rules check fields that are missing or empty. When one of them fails, Laravel skips the field's later rules. The one rule that doesn't do this is `Prohibited`. If a field the user shouldn't have sent is also malformed, the user sees both errors. To learn more about rules that only apply when another field has a certain value, such as `RequiredIf`, check out [conditional rules](#conditional-rules).

Use `Accepted` for a checkbox that the user must tick, such as accepting your terms of service. A browser doesn't submit an unchecked checkbox at all, so an optional checkbox needs no rule: its `bool` field is `false` when the box isn't checked:

```go
package auth

import (
	"go.laravel.com/hash"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type Register struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	Terms      bool   `json:"terms"`
	Newsletter bool   `json:"newsletter"`
}

func (Register) Rules() validation.Rules {
	return validation.Rules{
		"email":    {rule.Required, rule.Email},
		"password": {rule.Required, rule.Min(8), hash.Password, rule.Confirmed},
		"terms":    {rule.Accepted},
	}
}
```

<a name="database-records"></a>
### Database records

`Unique` checks that no row of a table already has the submitted value, such as an email address that's already taken. `Exists` checks that some row of a table has the submitted value, such as the ID of a category the user picked. Pass each rule the table's name, then the column's name:

```go
type StorePost struct {
	Slug       string  `json:"slug"`
	CategoryID int64   `json:"category_id"`
	TagIDs     []int64 `json:"tag_ids"`
}

func (StorePost) Rules() validation.Rules {
	return validation.Rules{
		"slug":        {rule.Required, rule.Max(255), rule.Unique("posts", "slug")},
		"category_id": {rule.Required, rule.Exists("categories", "id")},
		"tag_ids":     {rule.Max(20)},
		"tag_ids.*":   {rule.Exists("tags", "id")},
	}
}
```

Both rules query the request's [database](database.md), inside the request's transaction when it has one. When they fail, the user sees messages such as "The slug has already been taken." and "The selected category id is invalid."

Each rule checks one value. To check each ID in a list, give the rule to the list's items, as `tag_ids.*` does in this example. That runs one query per item, so limit how many items the list may hold with `rule.Max`.

The comparison follows the column's collation. A MySQL column with a case-insensitive collation finds `Taylor@example.com` when the row has `taylor@example.com`, while PostgreSQL and SQLite compare text exactly. So on PostgreSQL and SQLite, lowercase email addresses before they're validated and stored, such as with a middleware that [transforms the input](requests.md#input-in-middleware).

<a name="ignoring-a-row"></a>
#### Ignoring a row

When users update their profile, their current email address is already in the `users` table, so a plain `Unique` rule reports it as taken. Build the rules from the request, where you know whose row it is, and skip that row with `Ignore`. This handler runs behind the [`auth` middleware](authentication.md), so `r.User` always returns a user:

```go
package profile

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type UpdateEmail struct {
	Email string `json:"email"`
}

func (UpdateEmail) Rules(r *web.Request) (validation.Rules, error) {
	user := r.User[models.User]()

	return validation.Rules{
		"email": {rule.Required, rule.Email, rule.Unique("users", "email").Ignore(user.ID)},
	}, nil
}
```

`Ignore` skips the row whose `id` column holds the ID you pass. A page that edits another record has the same problem. On `PUT /teams/{team}`, the team's own row already holds its current name, so pass the team's ID instead, as the [`RenameTeam` form](#adding-rules-in-the-handler) does.

<a name="filtering-rows"></a>
#### Filtering rows

Sometimes only some rows should count, such as categories that haven't been archived. `Where` limits a `Unique` or `Exists` rule to the rows whose column holds a value, or is null when the value is `nil`. For example, this rule only accepts categories that aren't archived:

```go
"category_id": {rule.Required, rule.Exists("categories", "id").Where("archived_at", nil)},
```

For conditions that `Where` can't express, `WhereGroup` takes a function that adds them to a [query](queries.md). Laravel puts the conditions in parentheses, so an `OrWhere` stays inside them. For example, in a `Rules` method that takes the request, this rule accepts a public category or one the user owns:

```go
user := r.User[models.User]()

categories := rule.Exists("categories", "id").WhereGroup(func(q *db.Query) *db.Query {
	return q.Where("visibility", "=", "public").OrWhere("owner_id", "=", user.ID)
})
```

When a condition needs a route parameter, build the rules from the request. Here, an invitation's email must be unique within the team in the route, not across all teams:

```go
package invitations

import (
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type StoreInvitation struct {
	Email string `json:"email"`
}

func (StoreInvitation) Rules(r *web.Request) (validation.Rules, error) {
	team, err := r.PathInt("team")
	if err != nil {
		return nil, err
	}

	return validation.Rules{
		"email": {rule.Required, rule.Email, rule.Unique("members", "email").Where("team_id", team)},
	}, nil
}

// POST /teams/{team}/invitations
func Store(r *web.Request) *web.Response {
	var form StoreInvitation
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	// Send the invitation...

	return web.Back()
}
```

<a name="current-password"></a>
### Current password

`auth.CurrentPassword` checks that the field matches the logged-in user's password. Use it on forms that change a user's password or email address:

```go
package profile

import (
	"go.laravel.com/auth"
	"go.laravel.com/hash"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type UpdatePassword struct {
	CurrentPassword string `json:"current_password"`
	Password        string `json:"password"`
}

func (UpdatePassword) Rules() validation.Rules {
	return validation.Rules{
		"current_password": {rule.Required, auth.CurrentPassword},
		"password":         {rule.Required, rule.Min(8), hash.Password, rule.Confirmed},
	}
}
```

The rule fails with "The password is incorrect." for a wrong password and for a guest. It reads the user from the session or a [request guard](authentication.md#stateless-authentication).

Give every new password the [`hash.Password`](hashing.md#password-length) rule, as this form does. It keeps the password within the 72 bytes that bcrypt hashes.

<a name="files"></a>
### Files

To validate an [uploaded file](requests.md#files), declare it as a `*web.Upload` field and give the field the file's rules. Your handler then receives the file in the validated struct, so it may store the file. For example, say your `User` model has an `avatar_path` column:

```go
package profile

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/storage"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type UpdateProfile struct {
	Name   string      `json:"name"`
	Avatar *web.Upload `json:"avatar"`
	Resume *web.Upload `json:"resume"`
}

func (UpdateProfile) Rules() validation.Rules {
	return validation.Rules{
		"name":   {rule.Required, rule.Max(255)},
		"avatar": {rule.Required, rule.Image, rule.Max(2048)},
		"resume": {rule.Mimes("pdf"), rule.Max(10240)},
	}
}

func Update(r *web.Request) *web.Response {
	var form UpdateProfile
	if err := r.Validate(&form); err != nil {
		return web.Fail(err)
	}

	path, err := form.Avatar.Store(r, storage.Use("public"), "avatars")
	if err != nil {
		return web.Fail(err)
	}

	user := r.User[models.User]()
	if err := model.Update(r, user, db.Values{"avatar_path": path}); err != nil {
		return web.Fail(err)
	}

	return web.Back()
}
```

A `*web.Upload` field is `nil` when the request sends no file, so the optional `Resume` field needs no extra rule. For an `<input type="file" name="photos[]" multiple>`, declare the field as a `[]*web.Upload`. Rules on `photos` count the files, and rules on `photos.*` check each file, as in `"photos.*": {rule.Image, rule.Max(5120)}`.

| Rule | Passes when the field is |
| --- | --- |
| `File` | An uploaded file |
| `Image` | A JPEG, PNG, GIF, BMP, or WebP image |
| `Mimes("pdf", "zip")` | A file in one of these formats, named by extension |
| `MIMETypes("video/*")` | A file of one of these MIME types. `video/*` passes any video |
| `Extensions("csv")` | A file whose name has one of these extensions |
| `Min(10)` | A file of at least 10 kilobytes |
| `Max(2048)` | A file of at most 2,048 kilobytes |

`Image`, `Mimes`, and `MIMETypes` check the file's contents, not the name the user gave it or the type the browser claims, so a renamed executable fails `Image`. SVG fails `Image`, because an SVG can carry scripts.

`Extensions` only looks at the end of the file's name, such as `.csv`, so it can't tell whether a file named `contacts.csv` really is a CSV. Pair `Extensions` with `Mimes` when the format matters.

By default, a request may be up to 16 MiB and upload at most 20 files, and Laravel rejects a larger form before validation reads it. To accept larger files on a route, check out the routing guide's section on [request limits](routing.md#request-limits).

<a name="conditional-rules"></a>
## Conditional rules

Some fields matter only when another field has a certain value. A shipping address is required when the customer wants delivery, and pickup instructions make no sense then. Give such fields a rule that names the other field:

```go
type StoreShipment struct {
	Delivery    string `json:"delivery"`
	Address     string `json:"address"`
	PickupNotes string `json:"pickup_notes"`
}

func (StoreShipment) Rules() validation.Rules {
	return validation.Rules{
		"delivery":     {rule.Required, rule.In("ship", "pickup")},
		"address":      {rule.RequiredIf("delivery", "ship")},
		"pickup_notes": {rule.ProhibitedIf("delivery", "ship")},
	}
}
```

| Rule | The field is required, or must be empty |
| --- | --- |
| `RequiredIf("delivery", "ship")` | Required when `delivery` is `ship` |
| `RequiredUnless("delivery", "pickup")` | Required unless `delivery` is `pickup` |
| `RequiredWith("phone", "email")` | Required when any of the fields isn't empty |
| `RequiredWithAll("phone", "email")` | Required when none of the fields is empty |
| `RequiredWithout("phone", "email")` | Required when any of the fields is empty |
| `RequiredWithoutAll("phone", "email")` | Required when all of the fields are empty |
| `RequiredIfAccepted("terms")` | Required when the field is [accepted](#presence-and-acceptance) |
| `RequiredIfDeclined("terms")` | Required when the field is declined |
| `ProhibitedIf("delivery", "pickup")` | Empty when `delivery` is `pickup` |
| `ProhibitedUnless("delivery", "ship")` | Empty unless `delivery` is `ship` |
| `ProhibitedIfAccepted("terms")` | Empty when the field is accepted |
| `ProhibitedIfDeclined("terms")` | Empty when the field is declined |
| `Prohibits("phone", "email")` | The other fields must be empty when this one isn't |
| `AcceptedIf("delivery", "ship")` | Accepted when `delivery` is `ship` |
| `DeclinedIf("delivery", "ship")` | Declined when `delivery` is `ship` |

Each `Required` and `Prohibited` rule has `Present` and `Missing` forms too, which ask whether a field was submitted at all, rather than whether it's empty: `PresentIf`, `PresentUnless`, `PresentWith`, `PresentWithAll`, `MissingIf`, `MissingUnless`, `MissingWith`, and `MissingWithAll`.

To check a field inside a nested object, name it with "dot" notation. For example, this order requires a phone number when its shipping address is in the US:

```go
"phone": {rule.RequiredIf("shipping.country", "US")},
```

A conditional rule names the other field by its `json` name, as the request sends it, such as `shippingCountry` for a field tagged `json:"shippingCountry"`.

The value a rule compares with must match exactly, so `RequiredIf("country", "US")` doesn't apply when the request sends `"us"`.

Booleans and numbers are more forgiving. HTML forms send every value as text, so a checked checkbox arrives as `"on"` rather than `true`. Laravel accounts for this, so `rule.RequiredIf("gift", true)` applies whether a JSON client sends `true` or a form sends `"on"`. In the same way, `rule.RequiredIf("guests", 2)` matches both `2` and `"2"`.

For a condition these rules don't cover, add the rule with an `if` in a `Rules` method. To learn more, check out [adding rules from the request](#adding-rules-from-the-request).

<a name="nested-objects"></a>
## Nested objects

Sometimes a request nests related fields inside an object, such as the shipping address of a checkout. A JSON client sends the address as an object, as in `{"shipping": {"city": "Chicago"}}`, and an HTML form names the address's fields with brackets, as in `<input name="shipping[city]">`. Laravel reads both into the same struct.

To give rules to the fields inside the object, write each rule's key as a path through the input, with a dot between levels:

```go
type StoreOrder struct {
	Email    string  `json:"email"`
	Shipping Address `json:"shipping"`
}

type Address struct {
	Street  string `json:"street"`
	City    string `json:"city"`
	Country string `json:"country"`
}

func (StoreOrder) Rules() validation.Rules {
	return validation.Rules{
		"email":            {rule.Required, rule.Email},
		"shipping.street":  {rule.Required, rule.Max(255)},
		"shipping.city":    {rule.Required},
		"shipping.country": {rule.Required, rule.Size(2)},
	}
}
```

If the shipping address is missing its city, Laravel reports the error under `shipping.city`, so your form can show it next to the right input.

<a name="rules-on-a-nested-struct"></a>
### Rules on a nested struct

Sometimes several forms share a struct, such as an `Address` that a checkout form sends for shipping and billing, and a profile form sends for the user's home. Rather than repeat the address's rules in every form, give the `Address` struct a `Rules` method of its own. Its keys name the address's own fields, and Laravel checks every `Address` inside a validated form with those rules:

```go
type Checkout struct {
	Shipping Address  `json:"shipping"`
	Billing  *Address `json:"billing"`
}

type Address struct {
	Street  string `json:"street"`
	Country string `json:"country"`
	State   string `json:"state"`
}

func (Address) Rules() validation.Rules {
	return validation.Rules{
		"street":  {rule.Required, rule.Max(255)},
		"country": {rule.Required, rule.Size(2)},
		"state":   {rule.RequiredIf("country", "US")},
	}
}
```

A rule that names another field, such as `RequiredIf("country", "US")`, reads that field from the same struct, so each address checks its own country. `Billing` is a pointer, so a customer may leave out the billing address, such as to be billed at the shipping address. When the request does include a billing address, Laravel checks it with the same `Address` rules.

A nested struct's `Labels` and `Messages` methods apply to its own fields, so the `Address` struct may name `state` "state or province" in every form that holds an address. The form's own rules run first, so `"shipping.street": {rule.Max(100)}` in `Checkout` adds to the address's rules rather than replacing them.

<a name="validating-lists"></a>
## Validating lists

Many forms send lists, such as the items in an order or the tags on a post. To give rules to each item of a list, write a `*` in the rule's key where the item's position goes. A slice of a struct with its own `Rules` method, such as `[]OrderItem`, validates every item with those rules:

```go
type StoreOrder struct {
	Items []OrderItem `json:"items"`
	Tags  []string    `json:"tags"`
}

func (StoreOrder) Rules() validation.Rules {
	return validation.Rules{
		"items":  {rule.Required, rule.Max(50)},
		"tags":   {rule.Max(10)},
		"tags.*": {rule.Required, rule.Max(50), rule.Distinct},
	}
}

type OrderItem struct {
	ProductID int64   `json:"product_id"`
	Quantity  int     `json:"quantity"`
	Price     float64 `json:"price"`
	Cost      float64 `json:"cost"`
}

func (OrderItem) Rules() validation.Rules {
	return validation.Rules{
		"product_id": {rule.Required, rule.Exists("products", "id")},
		"quantity":   {rule.Required, rule.Between(1, 99)},
		"price":      {rule.GT("cost")},
	}
}
```

Rules on `tags` apply to the list itself, so `rule.Max(10)` limits how many tags it holds, and `rule.Required` would reject an empty list. Laravel reports an item's errors in "dot" notation, with the item's position in the list, such as `items.2.quantity` for the quantity of the third item, or `tags.3` for the fourth tag. Forms submit lists with brackets, as in `tags[]=go` or `items[0][quantity]=2`, and JSON clients send arrays.

An item of a list can't be empty unless its type can hold "nothing". For example, a cleared `<input name="tags[]">` sends a blank item, which `ConvertEmptyStrings` turns into `null`, and a JSON client may send `"tags": ["go", null]`. Rules skip a `null` value, but an `int64` or `string` has no value for it, so Laravel fails the item with the `required` message, such as "The tags.1 field is required.", whatever the item's rules are. That way, a `[]int64` of IDs never reaches your handler holding a `0` that its `Exists` rule didn't check. If a list may hold empty items, declare them as pointers, such as `[]*string`, and each empty item is `nil`.

`GT("cost")` in `OrderItem`'s rules compares each item's price with that item's own cost. If you'd rather keep every rule in the form, write `"items.*.price": {rule.GT("items.*.cost")}`, and Laravel matches the two `*`s to the same item.

| Rule | Passes when the list |
| --- | --- |
| `Min(1)` | Has at least 1 item |
| `Max(10)` | Has at most 10 items |
| `Distinct` | Has no duplicate items, when given to the items, as in `"tags.*"` |
| `Contains("editor")` | Includes every one of the listed values |
| `DoesntContain("admin")` | Includes none of the listed values |
| `List` | Has keys `0`, `1`, `2`, and so on, in order |
| `AllowedKeys("theme", "locale")` | Is a map whose keys are all among these |
| `RequiredKeys("theme")` | Is a map that has every one of these keys |

For example, a user's preferences might arrive as a map of settings. You don't want to store keys your application doesn't know about, and every user needs a theme. `AllowedKeys` rejects keys you don't expect, and `RequiredKeys` requires some keys to exist:

```go
type UpdatePreferences struct {
	Preferences map[string]string `json:"preferences"`
}

func (UpdatePreferences) Rules() validation.Rules {
	return validation.Rules{
		"preferences": {rule.Required, rule.AllowedKeys("theme", "locale"), rule.RequiredKeys("theme")},
	}
}
```

`{"preferences": {"theme": "dark"}}` passes. An `admin` key fails `AllowedKeys`, and sending only `locale` fails `RequiredKeys`.

<a name="contains-and-distinct"></a>
### Contains and distinct

`Contains`, `DoesntContain`, and `Distinct` compare items exactly. Text is case-sensitive, and `1` and `"1"` are different, so `rule.Contains("1")` doesn't pass the JSON number `1`. `Distinct` reports every item that repeats another, so `["member", "owner", "member"]` gets an error under `roles.0` and `roles.2`:

```go
type UpdateRoles struct {
	Roles []string `json:"roles"`
}

func (UpdateRoles) Rules() validation.Rules {
	return validation.Rules{
		"roles":   {rule.Required, rule.Contains("member"), rule.DoesntContain("owner")},
		"roles.*": {rule.Distinct},
	}
}
```

<a name="custom-messages-and-labels"></a>
## Custom messages and labels

Every built-in rule has an English message with the field's name filled in, such as "The email field is required." To show a different name in the messages, such as "email address" instead of "email", give the struct a `Labels` method. To replace a rule's message entirely, give the struct a `Messages` method:

```go
func (StoreUser) Labels() validation.Labels {
	return validation.Labels{"email": "email address"}
}

func (StoreUser) Messages() validation.Messages {
	return validation.Messages{
		"email.required": "Please enter your :attribute.",
	}
}
```

A missing email now reads "Please enter your email address.", and an invalid one reads "The email address field must be a valid email address." Labels change only the message, not the field's key in `errors`.

A message key is the field's path and the rule's name in snake case, such as `max` for `rule.Max` and `required_if` for `rule.RequiredIf`. A rule's name alone, such as `required`, replaces its message for every field. For a list's items, write the key with a `*`, as in `"tags.*.distinct": "Tag #:position is listed twice."`.

When a rule's message mentions another field, it uses that field's label too. For example, if `starts_on` has the label "arrival date", and `ends_on` has the label "departure date", the `After("starts_on")` rule on `ends_on` fails with "The departure date field must be a date after arrival date."

Messages may use these placeholders:

| Placeholder | Value |
| --- | --- |
| `:attribute` | The field's label. Without one, its path with underscores and capital letters turned into lowercase words, so `last_name` and `lastName` read "last name", and `settings.time_zone` reads "settings.time zone". A path into a list stays exactly as it is, such as `tasks.1.estimate_minutes`, so give those fields a label |
| `:Attribute`, `:ATTRIBUTE` | The label with its first letter capitalized, or in capitals |
| `:min`, `:max`, `:size`, `:value`, `:digits`, `:decimal` | The rule's limit |
| `:other`, `:date` | The label of the field that a rule compares with |
| `:values` | The values that a rule compares with |
| `:format` | The layout of `DateFormat` |
| `:unexpected` | The keys that `AllowedKeys` rejected |
| `:index`, `:position` | The list item's index, from 0, or its position, from 1, for the key's first `*`. Labels may use them too, so the label `"invites.*": "invite #:position"` reads "invite #2" for `invites.1` |

A field's type checks its value too, even without a rule. For example, an `int` field rejects `"two"` with the `integer` rule's message, and a `bool` field rejects `"maybe"` with the `boolean` rule's message. To change the message for that check, give the form a message for the rule the type stands for:

```go
func (StoreTickets) Messages() validation.Messages {
	return validation.Messages{
		"quantity.integer": "Enter a whole number of tickets.",
	}
}
```

A field of a type that reads text, such as a `numeric.Decimal` or a `date.Date`, fails with the `numeric` or `date` rule's message. Any other such type fails with `invalid`, as in `"code.invalid"`. These messages only replace the message for a value that doesn't fit the field's type. Failures of the rules you give the field, such as `Required` or `Max`, keep their own messages.

<a name="custom-rules"></a>
## Custom rules

When the built-in rules don't cover a check, write your own. A rule is any type with a `Validate(ctx context.Context, field validation.Field) error` method. Return `nil` to accept the value, or `field.Fail` with a message to reject it. Then add the rule to a form's rules as you would a built-in rule. You don't register it anywhere:

```go
package rules

import (
	"context"
	"strings"

	"go.laravel.com/validation"
)

type Slug struct{}

func (Slug) Validate(ctx context.Context, field validation.Field) error {
	slug := field.String()
	if slug == "" || strings.Trim(slug, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return field.Fail("The :attribute field must be a slug.")
	}

	return nil
}
```

```go
"slug": {rule.Required, rule.Max(100), rules.Slug{}},
```

For a check that only one form needs, you may write the check inline instead. `rule.Func` turns a function into a rule:

```go
"username": {rule.Func(func(ctx context.Context, field validation.Field) error {
	if field.String() == "admin" {
		return field.Fail("The :attribute is reserved.")
	}

	return nil
})},
```

A `validation.Field` gives the rule what it needs to check:

- `Value` is the submitted value as the request sent it. A form sends only text, so a number from a form is a string here. Read it with `String`, `Number`, or `File` rather than by its Go type.
- `Path` is the field's path, such as `items.7.slug`.
- `Other("country")` returns another field of the same struct. In a [nested struct's rules](#rules-on-a-nested-struct), `Other("country")` reads the same address's country. Use "dot" notation to reach into a nested object, as in `Other("shipping.country")`.
- `Input()` returns the whole request's input, for reading a field outside the current struct, such as a top-level `currency` from inside an order item's rules.

`Fail`'s message may use `:attribute` for the field's label, and `:index` and `:position` for an item in a list. To let forms replace your rule's message, and to add placeholders of your own, return a `*validation.Failure` with the rule's name in `Rule`. A form's `Messages` method then finds the message by that name, as it does for a built-in rule, such as `"slug.slug"` or `"slug"`. `Replace` fills in your placeholders:

```go
return &validation.Failure{
	Rule:    "slug",
	Message: "The :attribute may only hold :allowed.",
	Replace: map[string]string{"allowed": "lowercase letters, numbers, and dashes"},
}
```

Like the built-in rules, a custom rule skips a field that's missing, blank, or `null`. To check those values too, give the rule an `Implicit() bool` method that returns `true`.

<a name="querying-the-database"></a>
### Querying the database

A rule receives the request's context, so it may query the database or call another service. For example, this rule passes a coupon code that exists and hasn't expired:

```go
package rules

import (
	"context"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/validation"
)

type ValidCoupon struct{}

func (ValidCoupon) Validate(ctx context.Context, field validation.Field) error {
	exists, err := db.Table("coupons").
		Where("code", "=", field.String()).
		Where("expires_at", ">", date.Now(ctx)).
		Exists(ctx)
	if err != nil {
		return err
	}

	if !exists {
		return field.Fail("The :attribute isn't a valid coupon.")
	}

	return nil
}
```

`db.Table` queries the request's database, inside the request's transaction when it has one. Put cheap rules first and add `rule.Bail`, so input that's already invalid never reaches the query. Return any error other than `field.Fail`'s, such as a failed query, as it is. It stops validation and reaches your error handler, rather than showing up as a field error.

<a name="validating-data-without-a-request"></a>
### Validating data without a request

Sometimes you'll need to check input that didn't come from a request, such as each row of a CSV file that a console command imports. Pass the data to a `validation.Validator`, and set `Type` to the struct the data binds to. The validator uses the struct's `Rules`, `Labels`, and `Messages` methods, as `r.Validate` does for a form. `Unique` and `Exists` query the database that `ctx` carries:

```go
package imports

import (
	"context"
	"reflect"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type ImportedUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (ImportedUser) Rules() validation.Rules {
	return validation.Rules{
		"name":  {rule.Required, rule.Max(255)},
		"email": {rule.Required, rule.Email, rule.Unique("users", "email")},
	}
}

func checkRow(ctx context.Context, row []string) (validation.Errors, error) {
	return validation.Validator{}.Validate(ctx, validation.Input{
		Data: map[string]any{"name": row[0], "email": row[1]},
		Type: reflect.TypeFor[ImportedUser](),
	})
}
```

`Validate` returns the fields that failed, in the order the struct declares them, and an empty list when the row passes. Each `validation.FieldError` holds a field's path and messages. `Validate` doesn't fill the struct, so build the struct from the data once the row passes.

<a name="testing"></a>
## Testing

The test client's responses have assertions for validation errors. They read the errors from a JSON response or from the session after a redirect:

```go
package feature_test

import (
	"net/url"
	"testing"

	"app/tests"
)

func TestAPostNeedsATitle(t *testing.T) {
	client := tests.New(t)

	client.PostJSON("/posts", map[string]any{"title": "", "body": "Hello, world."}).
		AssertStatus(422).
		AssertInvalid("title").
		AssertInvalidMessage("title", "is required").
		AssertValid("body")
}
```

`AssertInvalidMessage` checks that one of the field's messages contains the text. `AssertValid()` with no fields checks that there were no errors at all. For a page with [several forms](#pages-with-several-forms), check a named bag's errors with `AssertInvalidIn("login", "email")`, `AssertInvalidMessageIn`, and `AssertValidIn`.

A browser form that fails validation goes back to the page it came from. So to test a form, send the request `From` that page, then check the redirect, the errors, and the input Laravel flashed to the session:

```go
client.From("/posts/create").
	Post("/posts", url.Values{"title": {""}, "body": {"Hello, world."}}).
	AssertRedirectBackWithErrors("title").
	AssertSessionHasInput("body", "Hello, world.")
```

To learn more, check out the testing guide's section on [redirecting back](testing.md#redirecting-back).
