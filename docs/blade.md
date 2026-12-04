# Blade templates

- [Introduction](#introduction)
- [Creating Blade views](#creating-blade-views)
    - [Data and variables](#data-and-variables)
- [Displaying data](#displaying-data)
    - [Raw output](#raw-output)
    - [Blade and JavaScript frameworks](#blade-and-javascript-frameworks)
    - [Comments](#comments)
- [Expressions](#expressions)
    - [How values behave](#how-values-behave)
    - [Functions](#functions)
- [Directives](#directives)
    - [If statements](#if-statements)
    - [Authentication and authorization](#authentication-and-authorization)
    - [Switch statements](#switch-statements)
    - [Loops](#loops)
    - [The loop variable](#the-loop-variable)
    - [Setting variables with go](#setting-variables-with-go)
    - [Conditional classes and attributes](#conditional-classes-and-attributes)
    - [Forms](#forms)
- [Layouts](#layouts)
    - [Extending a layout](#extending-a-layout)
    - [Including subviews](#including-subviews)
    - [Stacks](#stacks)
    - [The once directive](#the-once-directive)
    - [Fragments](#fragments)
- [Components](#components)
    - [Anonymous components](#anonymous-components)
    - [Attributes](#attributes)
    - [Slots](#slots)
    - [Class components](#class-components)
    - [Dynamic components](#dynamic-components)
    - [Package components](#package-components)
- [Extending Blade](#extending-blade)
    - [Custom directives](#custom-directives)
    - [Custom if statements](#custom-if-statements)
    - [Displaying your own types](#displaying-your-own-types)
    - [Injecting services](#injecting-services)
    - [Exposing values](#exposing-values)
- [Rendering inline Blade templates](#rendering-inline-blade-templates)
- [Coming from Blade for PHP](#coming-from-blade-for-php)

<a name="introduction"></a>
## Introduction

Blade is the templating language of Laravel for PHP. Laravel for Go brings its ideas to Go: directives such as `@if`, `@for`, and `@extends`, layouts with sections and stacks, and components written as `<x-alert>` tags. The expressions inside a Blade view are Go, so you write `{{ Post.Title }}` and `@for (_, post := range Posts)`.

A Blade view compiles to Go's [`html/template`](https://pkg.go.dev/html/template) when the application starts. A Blade view therefore escapes each value for the place it appears, and it uses the same helpers, [reloading](views.md#reloading-and-deploying-views), [fragments](views.md#rendering-fragments), and [test assertions](views.md#testing-views) as any other [view](views.md). You may mix Blade views and plain [templates](templates.md) in one application, and one may include the other.

<a name="creating-blade-views"></a>
## Creating Blade views

To create a Blade view, place a file with the `.blade.html` extension in `resources/views`. The view's name leaves out `.blade.html`, so `resources/views/posts/show.blade.html` is the `posts.show` view:

```html
<!-- resources/views/posts/show.blade.html -->

<article>
    <h1>{{ Post.Title }}</h1>
    <p>Written by {{ Post.Author.Name }}</p>
</article>
```

```go
func Show(r *web.Request) *web.Response {
	post, err := models.Query[models.Post]().Find(r.Context(), r.PathValue("post"))
	if err != nil {
		return web.Fail(err)
	}

	return web.View("posts.show", map[string]any{"Post": post})
}
```

Plain-text views for [mail](mail.md) use the `.blade.txt` extension. Their output isn't escaped as HTML. One directory can't hold both `welcome.html` and `welcome.blade.html`, because both files would be the `welcome` view.

<a name="data-and-variables"></a>
### Data and variables

A view reads the data that its handler passes by exported name. `Post` reads the `Post` field of a struct, or the `Post` key of a map, and `Post.Author.Name` reads fields as Go code does. Give the keys of a data map exported names, such as `Post` rather than `post`, so the view can read them.

A name that starts with a lowercase letter is a variable that the view set. `@for`, `@go`, and `@inject` set variables, and so do `@error` and `@session`. A variable exists until the block that set it ends. A `@section` or `@fragment` renders apart from the rest of the view, so it sees the view's data and `@inject` variables but not variables set outside it: set them inside the section. Reading a variable after its block, or reading a name that nothing set, is a compile error that names the file and line, so the mistake fails when the application starts rather than when a page renders.

<a name="displaying-data"></a>
## Displaying data

`{{ }}` displays a value, escaped for where it appears. `nil` displays nothing, a bool displays `true` or `false`, and a type with a `String` method displays the method's result:

```html
<p>Hello, {{ Name }}.</p>
<p>You have {{ len(Messages) }} new messages.</p>
```

<a name="raw-output"></a>
### Raw output

`{!! !!}` displays a value without escaping it as HTML text:

```html
<div>{!! Post.Body !!}</div>
```

> [!WARNING]
> Use `{!! !!}` only with HTML that your application wrote or sanitized. A user's raw input in `{!! !!}` is a cross-site scripting hole.

<a name="blade-and-javascript-frameworks"></a>
### Blade and JavaScript frameworks

Some JavaScript frameworks also use `{{ }}`. Write `@{{ }}` to leave the braces for the framework, or wrap a larger block in `@verbatim` and `@endverbatim`. Write `@@` before a word to show a literal `@`, as in `@@if`.

To hand a value to JavaScript, `@json` and `@js` write it as JSON:

```html
<script>
    const settings = @json(Settings);
    const name = @js(User.Name);
</script>
```

<a name="comments"></a>
### Comments

Blade comments don't appear in the HTML that the view returns:

```html
{{-- This comment won't be in the rendered HTML --}}
```

<a name="expressions"></a>
## Expressions

Expressions in `{{ }}`, in directives, and in a component's bound attributes are Go expressions. The compiler parses them with Go's own parser, and anything a view can't do is a compile error that names the file and line.

| Syntax | Example |
| --- | --- |
| Data and variables | `Title`, `post` |
| Fields and methods | `Post.Title`, `Post.Excerpt(20)`, `IsAdmin()` |
| Indexes and slices | `Settings["theme"]`, `Items[0]`, `Items[1:3]` |
| Literals | `"Hello"`, `` `raw` ``, `42`, `1.5`, `'x'`, `true`, `nil` |
| Maps | `M{"class": "active"}`, `map[string]int{"a": 1}` |
| Slices | `[]string{"a", "b"}`, `[]M{{"label": "Home"}}` |
| Arithmetic | `Price * 2`, `"Hello, " + Name` |
| Comparison | `==`, `!=`, `<`, `<=`, `>`, `>=` |
| Logic | `&&`, `\|\|`, `!` |
| Conversions | `int(x)`, `int64(x)`, `float64(x)`, `string(x)` |
| Predeclared functions | `len(x)`, `cond(c, a, b)`, `or(a, b)`, `print(a, b)`, `printf("%.2f", x)` |
| Values that you [expose](#exposing-values) | `OrderStatus.Shipped`, `OrderStatus.Label(s)` |

`M` is a map that keeps its keys in the order the view writes them, which `@class`, `@props`, and attribute defaults rely on. Read an `M` value by key, as in `item["name"]`. A method call such as `IsAdmin()` without a receiver calls a method of the view's data. A method whose first parameter is a `context.Context` receives the context of the render.

Go has no ternary operator, so views have two functions in its place. `cond(c, a, b)` returns `a` when `c` holds and `b` otherwise, and `or(a, b)` returns the first of its arguments that isn't a zero value:

```html
<span>{{ cond(Order.Paid, "Paid", "Due") }}</span>
<h1>{{ or(Title, "Untitled") }}</h1>
```

`cond` is a function, so Go evaluates all three arguments before it chooses one. When a branch would fail, such as reading a field of a `nil` pointer, write `@if` instead.

<a name="how-values-behave"></a>
### How values behave

Values follow Go's rules, with the untyped constants of a Go program:

- `7 / 2` is `3` and `7.0 / 2` is `3.5`, since integer division drops the remainder.
- `+` adds numbers or joins two strings.
- Numbers of different types compare by value, so an `int8` field equals the constant `2`. A named string type, such as `type Status string`, compares with a string.
- Comparing values of different kinds, such as a number and a string, fails the render with Go's error, `mismatched types`.
- `string(x)` returns a value of a named string type as a plain string, and displays any other value.
- `len` counts the bytes of a string, as Go does.
- Reading a map's missing key returns the zero value of the map's values, and indexing a slice out of range fails the render.

A condition, as in `@if`, `!`, `&&`, and `||`, is false for a zero value, an empty slice or map, and an empty slot or attribute list. Any other value is true, so the string `"0"` is true.

<a name="functions"></a>
### Functions

A view calls Laravel's [template helpers](templates.md#laravels-helpers) and the functions in your `ViewFuncs` option by name:

```html
<a href="{{ route("posts.show", "post", Post.ID) }}">{{ upper(Post.Title) }}</a>
<p>{{ config().App.Name }}, {{ date("2 Jan 2006", Post.PublishedAt) }}</p>
<input name="title" value="{{ old("title", Post.Title) }}">
```

Calling a function that isn't one of these is a compile error. To give views a function of your own, add it to [`ViewFuncs`](templates.md#functions-of-your-own), or [expose](#exposing-values) it under a name.

<a name="directives"></a>
## Directives

A directive starts with `@` and takes Go expressions in parentheses. Text that starts with `@` but isn't a directive, such as a CSS `@media` rule or an email address, stays as the view wrote it.

<a name="if-statements"></a>
### If statements

`@if`, `@elseif`, `@else`, and `@endif` choose what to render. `@unless` renders its content when the condition is false:

```html
@if (len(Records) == 1)
    I have one record!
@elseif (len(Records) > 1)
    I have multiple records!
@else
    I don't have any records!
@endif

@unless (User != nil)
    You're not signed in.
@endunless
```

`@env("local")` and `@production` check the application's environment. `@hasSection("navigation")` and `@sectionMissing("navigation")` check whether a child view filled a [section](#extending-a-layout). `@session("status")` renders its content when the session has the key, with its value in `value`:

```html
@session("status")
    <div class="alert">{{ value }}</div>
@endsession
```

<a name="authentication-and-authorization"></a>
### Authentication and authorization

`@auth` renders its content for a logged-in user, and `@guest` renders it for a guest. `user()` returns the user:

```html
@auth
    <span>{{ user().Name }}</span>
@endauth

@guest
    <a href="{{ route("login") }}">Log in</a>
@endguest
```

`@can`, `@cannot`, and `@canany` check an [ability](authorization.md). A Go view can't look a policy up by name, so pass the ability itself, from a function in your `ViewFuncs`, as the [templates guide](templates.md#users-and-abilities) shows:

```html
@can(updatePost(Post))
    <a href="{{ route("posts.edit", "post", Post.ID) }}">Edit</a>
@endcan
```

`@error("title")` renders its content when the field has a validation error, with the first message in `message`. `errors` is the request's [error bag](validation.md), with the `Any`, `Has`, `First`, `Get`, `All`, and `Count` methods:

```html
<input name="title" value="{{ old("title") }}">

@error("title")
    <p class="error">{{ message }}</p>
@enderror

@if (errors.Any())
    <p>Please fix {{ errors.Count() }} errors.</p>
@endif
```

<a name="switch-statements"></a>
### Switch statements

`@switch`, `@case`, `@default`, and `@endswitch` choose one block. As in Go, a case may list several values, and a case never falls through to the next one, so `@break` is optional:

```html
@switch(Order.Status)
    @case("shipped", "delivered")
        On its way
        @break
    @case("cancelled")
        Cancelled
    @default
        Processing
@endswitch
```

<a name="loops"></a>
### Loops

`@for` takes a Go `for` clause. A `range` clause loops over a slice, a map, an `M`, a string, an integer, or an `iter.Seq`, and a counter clause counts:

```html
@for (_, user := range Users)
    <p>This is user {{ user.ID }}</p>
@endfor

@for (plan, price := range Prices)
    <p>{{ plan }}: {{ price }}</p>
@endfor

@for (i := 0; i < 10; i++)
    The current value is {{ i }}
@endfor

@for (range 3)
    <span>★</span>
@endfor
```

As in Go, the first variable of a range over a slice is the index, so write `_, user` for the item. A range over a string gives each rune with its byte offset, and `string(r)` turns a rune back into text. `@empty` adds content for a loop with nothing to loop over:

```html
@for (_, user := range Users)
    <li>{{ user.Name }}</li>
@empty
    <p>No users</p>
@endfor
```

`@continue` and `@break` skip an item or end the loop, and may take a condition, as in `@continue(user.Type == 1)`. A counter clause compares its counter with `<`, `<=`, `>`, or `>=`, and steps it with `++`, `--`, `+=`, or `-=`. The loop counts the values before it starts, so the body can't change the counter.

<a name="the-loop-variable"></a>
### The loop variable

Inside a `range` loop, `loop` describes the current item:

| Field | Description |
| --- | --- |
| `loop.Index` | The index of the current item, starting at 0. |
| `loop.Iteration` | The current iteration, starting at 1. |
| `loop.Remaining` | The number of items after the current one. |
| `loop.Count` | The number of items in the list. |
| `loop.First` | Whether this is the first item. |
| `loop.Last` | Whether this is the last item. |
| `loop.Even` | Whether this is an even iteration. |
| `loop.Odd` | Whether this is an odd iteration. |
| `loop.Depth` | The nesting level of the loop, starting at 1. |
| `loop.Parent` | The parent loop's variable, in a nested loop. |
| `loop.Key` | The current item's index or key. |
| `loop.Value` | The current item. |

<a name="setting-variables-with-go"></a>
### Setting variables with go

`@go` runs Go statements that set variables and call functions. It takes one statement inline, or several in a block:

```html
@go(total := 0)

@go
    discount := or(Order.Discount, 0)
    total = Order.Subtotal - discount
    label := printf("%d items", len(Order.Items))
@endgo
```

`@go` takes `:=`, `=`, `+=` and the other assignment operators, `++` and `--`, `var x = value`, and function calls. A variable set inside a `@for` with `=` keeps its value after the loop, so a loop may add to a total. Control flow belongs to `@if`, `@for`, and `@switch`, and anything more than a few assignments belongs in your handler or in a function in `ViewFuncs`.

<a name="conditional-classes-and-attributes"></a>
### Conditional classes and attributes

`@class` writes a `class` attribute from an `M` of classes and conditions, or from a slice of classes. `@style` does the same for inline styles:

```html
<span @class(M{"p-4": true, "font-bold": IsActive, "bg-red": HasError})></span>

<span @style(M{"background-color: red": true, "font-weight: bold": IsActive})></span>
```

`@checked`, `@selected`, `@disabled`, `@readonly`, and `@required` write their attribute when the condition is true:

```html
<input type="checkbox" name="active" @checked(User.Active)>
```

<a name="forms"></a>
### Forms

`@csrf` writes the hidden [CSRF](csrf.md) token field, and `@method("PUT")` writes the hidden field that sets the request's method:

```html
<form method="POST" action="{{ route("posts.update", "post", Post.ID) }}">
    @csrf
    @method("PUT")
</form>
```

`@vite("resources/css/app.css", "resources/js/app.js")` writes the tags for [Vite](vite.md) assets, and `@viteReactRefresh` writes React's refresh script in development.

<a name="layouts"></a>
## Layouts

<a name="extending-a-layout"></a>
### Extending a layout

A layout defines the page's shared HTML and yields to its children with `@yield`:

```html
<!-- resources/views/layouts/app.blade.html -->

<html>
    <head>
        <title>App Name - @yield("title")</title>
    </head>
    <body>
        @section("sidebar")
            This is the master sidebar.
        @show

        <div class="container">
            @yield("content")
        </div>
    </body>
</html>
```

A child view names its layout with `@extends` and fills the sections. `@parent` adds the layout's content of the section:

```html
<!-- resources/views/child.blade.html -->

@extends("layouts.app")

@section("title", "Page Title")

@section("sidebar")
    @parent

    <p>This is appended to the master sidebar.</p>
@endsection

@section("content")
    <p>This is my body content.</p>
@endsection
```

`@yield` may take a default, as in `@yield("title", "Home")`.

<a name="including-subviews"></a>
### Including subviews

`@include` renders another view with the current data and variables, plus any values that you pass in an `M`:

```html
@include("shared.errors")

@include("orders.row", M{"compact": true})
```

The included view reads everything by exported name. A variable such as `order` is `Order` there, and the key `compact` is `Compact`.

`@includeIf` skips a view that doesn't exist. `@includeWhen` and `@includeUnless` include a view when a condition is true or false. `@includeFirst([]string{"custom.nav", "nav"})` includes the first view that exists. `@each("orders.row", Orders, "order", "orders.empty")` includes a view for each item of a list, with the item as `Order`, its index as `Key`, and the loop variable as `Loop`, and includes the last view when the list is empty.

<a name="stacks"></a>
### Stacks

`@push` adds content to a named stack, which a layout renders with `@stack`. Pushes from child views and components all reach the layout, even when they render after the stack:

```html
@push("scripts")
    <script src="/example.js"></script>
@endpush
```

```html
<head>
    @stack("scripts")
</head>
```

`@prepend` adds content to the start of a stack. `@pushOnce` and `@prependOnce` add it once per page, however many times the view renders. `@pushIf(condition, "scripts")` pushes only when the condition is true.

<a name="the-once-directive"></a>
### The once directive

`@once` renders its content once per page, which suits a script that a component needs no matter how many times the component appears:

```html
@once
    @push("scripts")
        <script>
            // Your custom JavaScript...
        </script>
    @endpush
@endonce
```

<a name="fragments"></a>
### Fragments

`@fragment` names part of a view that a handler may render alone, as [htmx](https://htmx.org) requests need. The handler restricts the response to the fragment with [`Fragment`](views.md#rendering-fragments):

```html
@fragment("user-list")
    <ul>
        @for (_, user := range Users)
            <li>{{ user.Name }}</li>
        @endfor
    </ul>
@endfragment
```

```go
return web.View("dashboard", data).Fragment("user-list")
```

<a name="components"></a>
## Components

<a name="anonymous-components"></a>
### Anonymous components

A component is a view under `resources/views/components` that other views render with an `<x-` tag. `resources/views/components/alert.blade.html` is the `<x-alert>` component, and `components/forms/input.blade.html` is `<x-forms.input>`. A component in `components/card/index.blade.html` or `components/card/card.blade.html` is `<x-card>`.

`@props` declares the component's props in an `M`, with their defaults. A prop without a default has `nil`. The component reads each prop by its exported name:

```html
<!-- resources/views/components/alert.blade.html -->

@props(M{"type": "info", "message": nil})

<div {{ Attributes.Merge(M{"class": "alert alert-" + Type}) }}>
    {{ Message }}
</div>
```

```html
<x-alert type="error" :message="Flash" class="mb-4" />
```

An attribute with a `:` prefix passes a Go expression, and one without passes a string. `:order` with no value passes the variable `order`. A prop name in kebab case, such as `alert-type`, is `AlertType` in the component.

A bound attribute's value sits inside the attribute's quotes, so a Go string inside it needs care. Inside parentheses, brackets, or braces, a `"` starts a Go string, as in `:title="cond(Done, "Done", "Open")"`. Elsewhere, write the string with backticks, or quote the attribute with single quotes.

A child component reads a value from a parent component with `@aware`, as in `@aware(M{"color": "gray"})`.

<a name="attributes"></a>
### Attributes

`Attributes` holds the tag's attributes that aren't props. `{{ Attributes }}` writes them. A `true` value writes the attribute's name alone, and a `false` or `nil` value leaves the attribute out.

A value that the tag writes as text, such as `href="/home"`, is written as it is. A bound or echoed value is escaped for its attribute as `html/template` escapes `{{ }}`. For example, a `javascript:` URL in `:href` becomes `#ZgotmplZ`, and a value in `:onclick` becomes a JavaScript string.

`Merge` adds default attributes. A given `class` or `style` adds to the default, and any other given attribute replaces its default:

```html
<div {{ Attributes.Merge(M{"class": "alert", "role": "alert"}) }}>
    {{ Slot }}
</div>
```

`Attributes` also has the `Class`, `Only`, `Except`, `Has`, `HasAny`, `Get`, `WhereStartsWith`, `WhereDoesntStartWith`, `First`, and `Prepends` methods. They're the methods of [`view.Attributes`](https://pkg.go.dev/go.laravel.com/view#Attributes).

<a name="slots"></a>
### Slots

`Slot` holds the content between the component's tags. A named slot uses an `<x-slot>` tag, and the component reads it by its exported name:

```html
<x-alert>
    <x-slot:title>Server error</x-slot>

    <strong>Whoops!</strong> Something went wrong!
</x-alert>
```

```html
<!-- resources/views/components/alert.blade.html -->

<div class="alert">
    @if (Title)
        <h2 {{ Title.Attributes.Class(M{"font-bold": true}) }}>{{ Title }}</h2>
    @endif
    {{ Slot }}
</div>
```

A slot is a [`view.Slot`](https://pkg.go.dev/go.laravel.com/view#Slot), with the `IsEmpty`, `IsNotEmpty`, and `HasActualContent` methods, and its tag's attributes in `Attributes`. A condition on an empty or missing slot is false. The content of a slot has the variables of the view that wrote it.

<a name="class-components"></a>
### Class components

A class component is a Go struct that prepares data for its view. The struct embeds `view.Component`, and its exported fields are its props:

```go
package components

import (
	"context"

	"go.laravel.com/view"

	"app/services"
)

type Alert struct {
	view.Component
	Type    string `prop:"type"`
	Message string `prop:"message,required"`
	Icon    string `prop:"-"`
}

func (a *Alert) Mount(ctx context.Context) error {
	a.Icon = services.From(ctx).Icons.For(a.Type)

	return nil
}

func (a *Alert) IsError() bool {
	return a.Type == "error"
}
```

A field's prop name is its name in kebab case, such as `alert-type` for `AlertType`, or the name in its `prop` tag. `required` fails the view when the tag doesn't set the prop, and `-` hides a field from the tag. A string attribute converts to the field's type, so `count="3"` sets an `int` field.

Register the component in the `Blade` option in `bootstrap/app.go`:

```go
import (
	"go.laravel.com/blade"

	"app/components"
)

Blade: []blade.Extension{
	blade.Component[components.Alert]("alert"),
},
```

`<x-alert>` now renders `resources/views/components/alert.blade.html`, which reads the struct's fields and methods:

```html
<div {{ Attributes.Class(M{"alert": true, "alert-danger": IsError()}) }}>
    {{ Icon }} {{ Message }}
</div>
```

A component's pointer may have these methods:

- `Mount(ctx context.Context) error` runs after the tag sets the props. It may read [services](services.md) and the request from `ctx`.
- `ShouldRender(ctx context.Context) bool` skips the component when it returns `false`.
- `View() string` names the component's view, in place of `components.<name>`.
- `Template() string` returns the component's Blade source, for a component without a view file.

<a name="dynamic-components"></a>
### Dynamic components

`<x-dynamic-component>` renders the component that its `component` attribute names:

```html
<x-dynamic-component :component="ComponentName" class="mt-4" />
```

<a name="package-components"></a>
### Package components

A [package's](packages.md) views have a namespace, so its components use `::` in the tag. `<x-billing::invoice>` renders the `billing::components.invoice` view. A package registers class components and other Blade extensions with `app.Blade` in its `Register` method:

```go
func (p *Package) Register(app *laravel.Registrar) error {
	app.Views("billing", views.Files)
	app.Blade(blade.Component[components.Invoice]("billing::invoice"))

	return nil
}
```

<a name="extending-blade"></a>
## Extending Blade

Every extension goes in the `Blade` option in `bootstrap/app.go`, or in a package's `app.Blade`.

<a name="custom-directives"></a>
### Custom directives

A directive returns `html/template` source, which may call your `ViewFuncs`. `args.Expr` compiles one of the directive's arguments, a Go expression, into a template operand:

```go
// bootstrap/app.go
ViewFuncs: func(ctx context.Context) template.FuncMap {
	return template.FuncMap{
		"money": func(cents int) string { return number.Cents(cents, "USD") },
	}
},

Blade: []blade.Extension{
	blade.Directive("money", func(args *blade.Args) (string, error) {
		return "{{ money " + args.Expr(0) + " }}", args.Err()
	}),
},
```

```html
<td>@money(Order.Total())</td>
```

The source is parsed with the view, so `html/template` escapes what it writes. `args.Raw` returns the arguments as the view wrote them, and `args.Len` counts them.

Laravel compiles views in parallel, so a directive's function may run for several views at once. Guard any state it shares with a lock.

<a name="custom-if-statements"></a>
### Custom if statements

`blade.If` registers a condition. Its function returns a `bool` and may take the render's `context.Context` first:

```go
blade.If("disk", func(ctx context.Context, name string) bool {
	return config.From(ctx).Filesystems.Default == name
}),
```

```html
@disk("local")
    <!-- The application is using the local disk... -->
@elsedisk("s3")
    <!-- The application is using the s3 disk... -->
@else
    <!-- The application is using some other disk... -->
@enddisk

@unlessdisk("local")
    <!-- The application is not using the local disk... -->
@enddisk
```

<a name="displaying-your-own-types"></a>
### Displaying your own types

A type with a `String` method already displays with it. For a type that you don't own, `blade.Stringable` registers a function that displays it:

```go
blade.Stringable(func(m money.Money) string { return m.Format("en_US") }),
```

<a name="injecting-services"></a>
### Injecting services

`@inject` gives a view one of your [services](services.md) as a variable. The second argument names a field of your services struct:

```html
@inject("metrics", "Metrics")

<div>Monthly revenue: {{ metrics.MonthlyRevenue() }}</div>
```

`@inject` also resolves a package's services by their type's name, and `config`, `db`, and `storage`. To give views something else, register it with `blade.Inject`:

```go
blade.Inject("geo", func(ctx context.Context) any { return geo.For(ctx) }),
```

Your services are built after the views compile, so an unknown name fails when the view renders.

<a name="exposing-values"></a>
### Exposing values

`blade.Expose` gives every view values and functions under one name, which views read as Go code reads a package:

```go
blade.Expose("OrderStatus", map[string]any{
	"Pending": orders.Pending,
	"Shipped": orders.Shipped,
	"Label":   orders.StatusLabel,
}),
```

```html
@if (Order.Status == OrderStatus.Shipped)
    {{ OrderStatus.Label(Order.Status) }}
@endif
```

An exposed name is in scope in every view, and takes precedence over a field of the view's data with the same name. Reading a member that you didn't expose is a compile error. A function member may take the render's `context.Context` first.

<a name="rendering-inline-blade-templates"></a>
## Rendering inline Blade templates

`blade.Render` renders Blade source written as a string, with the application's components and extensions. Each source compiles once and stays compiled until the views reload, so pass sources from a fixed set rather than building them from data:

```go
html, err := blade.Render(r.Context(), "Hello, {{ Name }}", map[string]any{"Name": "Julian"})
```

<a name="coming-from-blade-for-php"></a>
## Coming from Blade for PHP

Blade for Go keeps Blade's directives, layouts, and components, and writes expressions in Go. If you know Blade for PHP, these are the changes:

| Blade for PHP | Blade for Go |
| --- | --- |
| `{{ $post->title }}` | `{{ Post.Title }}` |
| `@foreach ($posts as $post)` | `@for (_, post := range Posts)` |
| `@forelse ... @empty ... @endforelse` | `@for ... @empty ... @endfor` |
| `@for ($i = 0; $i < 3; $i++)` | `@for (i := 0; i < 3; i++)` |
| `$loop->first` | `loop.First` |
| `@php($total = 0)` | `@go(total := 0)` |
| `['class' => 'active']` | `M{"class": "active"}` |
| `['a', 'b']` | `[]string{"a", "b"}` |
| `'Hello, ' . $name` | `"Hello, " + Name` |
| `$a ? $b : $c` | `cond(a, b, c)` |
| `$title ?? 'Untitled'` | `or(Title, "Untitled")` |
| `count($items)` | `len(Items)` |
| `@isset($user)` | `@if (User != nil)` |
| `@use('App\Status')` and `Status::Shipped` | `blade.Expose` and `OrderStatus.Shipped` |
| `$attributes->merge([...])` | `Attributes.Merge(M{...})` |
| `{{ $slot }}` | `{{ Slot }}` |

A few things differ beyond syntax:

- Values follow [Go's rules](#how-values-behave). Integer division drops the remainder, comparing a number with a string is an error, and the string `"0"` is true.
- A `@case` never falls through to the next case.
- `@can` takes an ability, not an ability's name.
- `@while`, `@unset`, `@component`, and `@slot` aren't available. Loop with `@for`, and write components as `<x-` tags.
- `@lang`, `@choice`, and `__()` aren't available, because Laravel for Go has no translations yet.
- `@inject` checks its service's name when the view renders, not when it compiles.
