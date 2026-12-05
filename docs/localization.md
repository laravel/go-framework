# Localization

- [Introduction](#introduction)
    - [Configuring the locale](#configuring-the-locale)
    - [Changing the locale of a request](#changing-the-locale-of-a-request)
- [Defining translation strings](#defining-translation-strings)
    - [Using short keys](#using-short-keys)
    - [Using translation strings as keys](#using-translation-strings-as-keys)
    - [Adding the files to your application](#adding-the-files-to-your-application)
- [Retrieving translation strings](#retrieving-translation-strings)
    - [Replacing parameters in translation strings](#replacing-parameters-in-translation-strings)
    - [Pluralization](#pluralization)
- [Translating views](#translating-views)
- [Translating Inertia pages](#translating-inertia-pages)
- [Testing](#testing)

<a name="introduction"></a>
## Introduction

Laravel's localization features let your application show its text in your users' languages. You keep each language's text in JSON translation files in `resources/lang`, and retrieve it with `lang.Get` and `lang.Choice`, or with the `__` and `transChoice` helpers in your views.

Laravel reads two kinds of translation files. A file in a directory named for a language holds a group of lines, each found by a short key such as `messages.welcome`. A file named for a language holds lines keyed by their text in your default language, which suits an application with many strings to translate:

```text
/resources
    /lang
        es.json
        /en
            messages.json
        /es
            messages.json
```

<a name="configuring-the-locale"></a>
### Configuring the locale

Your application's default language, or locale, is the `APP_LOCALE` variable in your `.env` file. When the locale has no translation for a short key, Laravel uses the line from the fallback locale, `APP_FALLBACK_LOCALE`. Both are `en` unless you set them:

```ini
APP_LOCALE=es
APP_FALLBACK_LOCALE=en
```

Name a locale for a language and a territory with an underscore between them, such as `pt_BR`, and name its files the same way.

<a name="changing-the-locale-of-a-request"></a>
### Changing the locale of a request

To translate a request into another language, such as the one a user chose in their settings, attach the locale to the request's context with `lang.WithLocale` in a [middleware](middleware.md). Your handlers, and the views they render, then translate into it:

```go
package middleware

import (
	"go.laravel.com/lang"
	"go.laravel.com/web"
)

func SetLocale(r *web.Request, next web.Next) *web.Response {
	locale, _ := r.Session().Value[string]("locale")

	return next(r.WithContext(lang.WithLocale(r, locale)))
}
```

An empty locale leaves `APP_LOCALE` in effect, so a visitor who hasn't chosen a language sees your default. Add the middleware to the `web` group in `bootstrap/app.go`, before `inertia.Middleware`, so the props that your `share` function returns are translated too:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Web.Append(auth.Session[models.User]{})
	m.Web.Append(web.MiddlewareFunc(middleware.SetLocale))
	m.Web.Append(inertia.Middleware{
		Share:     share,
		ErrorPage: "Error",
	})
},
```

To read the locale that a request translates into, call `lang.Locale(r)`.

A [queued job](queues.md) doesn't receive the locale of the request that dispatched it. Store the locale in a field of the job, and attach it to the job's context in its `Handle` method:

```go
func (j SendWelcomeEmail) Handle(ctx context.Context) error {
	ctx = lang.WithLocale(ctx, j.Locale)

	// Send the welcome email in the user's language...

	return nil
}
```

<a name="defining-translation-strings"></a>
## Defining translation strings

<a name="using-short-keys"></a>
### Using short keys

Group related lines in a JSON file in a directory named for the language, such as `resources/lang/en/messages.json`. A line's key is the file's name, a dot, and the line's name:

```json
{
    "welcome": "Welcome to our application!"
}
```

`lang.Get(r, "messages.welcome")` returns `Welcome to our application!`. Objects nest lines, so the key of `{"nav": {"home": "Home"}}` is `messages.nav.home`. Every line must be a string. A group may also sit in a directory, so the `title` line of `resources/lang/en/admin/users.json` is `admin/users.title`.

When the locale's files don't have a short key, Laravel uses the fallback locale's line, so a page that you've only partly translated shows your default language where a translation is missing.

<a name="using-translation-strings-as-keys"></a>
### Using translation strings as keys

An application with many strings to translate can get hard to manage when every string needs a short key. Instead, you may key a line by its text in your default language, in a JSON file named for the language at the root of `resources/lang`. For example, `resources/lang/es.json` translates text into Spanish:

```json
{
    "I love programming.": "Me encanta programar."
}
```

`lang.Get(r, "I love programming.")` returns `Me encanta programar.` for a request in Spanish. A text that the locale's file doesn't translate is shown as it is, so your default language needs no file of its own. `lang.Get` doesn't read the fallback locale's file for these lines, while `lang.Choice` does when the locale's file doesn't have the text.

<a name="adding-the-files-to-your-application"></a>
### Adding the files to your application

Laravel reads your translation files from the `Lang` option in `bootstrap/app.go`. Embed `resources/lang` in your binary alongside your views in `resources/resources.go`, so you still deploy a single file:

```go
package resources

import (
	"embed"
	"io/fs"
)

//go:embed views lang
var files embed.FS

var (
	Views, _ = fs.Sub(files, "views")
	Lang, _  = fs.Sub(files, "lang")
)
```

Then pass it to Laravel:

```go
func Options() laravel.Options {
	return laravel.Options{
		// ...
		Views: resources.Views,
		Lang:  resources.Lang,
	}
}
```

Laravel expects each language's files at the root of `Lang`, so pass the `resources/lang` directory with `fs.Sub`, not the embedded files themselves.

Laravel reads every translation file once, when your application starts. A file that it can't read, such as one with a value that isn't a string, stops the application with an error that names the file. Since the files are compiled into your binary, `laravel dev` shows your edits to them after its next rebuild, such as when you save a `.go` file.

<a name="retrieving-translation-strings"></a>
## Retrieving translation strings

`lang.Get` returns the line for a key in the locale of the context you pass it, such as the request:

```go
package posts

import (
	"go.laravel.com/lang"
	"go.laravel.com/web"
)

func Store(r *web.Request) *web.Response {
	// Create the post...

	r.Session().Flash("status", lang.Get(r, "messages.published"))

	return web.Redirect("/posts")
}
```

When neither the locale nor the fallback locale has a line for the key, `lang.Get` returns the key itself, so a missing translation is easy to spot.

<a name="replacing-parameters-in-translation-strings"></a>
### Replacing parameters in translation strings

A line may hold placeholders, each a name that starts with a colon:

```json
{
    "welcome": "Welcome, :name"
}
```

Pass the placeholders' values to `lang.Get` as names and values in pairs:

```go
lang.Get(r, "messages.welcome", "name", user.Name)
```

A value may be of any type, such as a number. A pointer shows what it points to, and `nil` shows nothing.

A placeholder written in capitals takes the value in capitals, and a placeholder that starts with a capital letter takes the value with its first letter in capitals:

```json
{
    "welcome": "Welcome, :NAME",
    "goodbye": "Goodbye, :Name"
}
```

`lang.Get(r, "messages.welcome", "name", "dayle")` returns `Welcome, DAYLE`, and `goodbye` returns `Goodbye, Dayle`.

<a name="pluralization"></a>
### Pluralization

Languages have different rules for plurals, so a line may hold a form for each, separated by `|`. `lang.Choice` picks the form that suits a count:

```json
{
    "apples": "There is one apple|There are many apples"
}
```

```go
lang.Choice(r, "messages.apples", 10) // "There are many apples"
```

A form may start with a condition that chooses it: `{n}` for a count of exactly `n`, or `[from,to]` for a count from `from` to `to`, where `*` leaves a side of the range open:

```json
{
    "apples": "{0} There are none|[1,19] There are some|[20,*] There are many"
}
```

The `:count` placeholder holds the count, unless you pass a value of your own:

```json
{
    "minutes_ago": "{1} :count minute ago|[2,*] :count minutes ago"
}
```

```go
lang.Choice(r, "messages.minutes_ago", 5) // "5 minutes ago"
```

Without conditions, `lang.Choice` picks the form by the plural rules of the line's language. English, Spanish, and German take a singular and a plural, French uses its singular for zero too, and Japanese and Chinese take one form. Languages with more forms list them in order, so Russian's lines give the form for 1 (and 21), then for 2 to 4, then for the rest:

```json
{
    "apples": ":count яблоко|:count яблока|:count яблок"
}
```

<a name="translating-views"></a>
## Translating views

In your [templates](templates.md), `__` takes the same arguments as `lang.Get`, and `transChoice` takes those of `lang.Choice`. `locale` returns the locale for your layout's `lang` attribute, with a dash between its parts, like `pt-BR`:

```html
<html lang="{{locale}}">
	<body>
		<h1>{{__ "messages.welcome" "name" .User.Name}}</h1>
		<p>{{__ "I love programming."}}</p>
		<p>{{transChoice "messages.apples" (len .Apples)}}</p>
	</body>
</html>
```

A translation is escaped like the rest of your view's output. The helpers also work in [mail views](mail.md#mail-views), in the locale of the context that renders the mail.

<a name="translating-inertia-pages"></a>
## Translating Inertia pages

[Inertia](inertia.md) pages render in the browser, so translate their text in your handler and pass it as props:

```go
return inertia.Render("Welcome", inertia.Props{
	"greeting": lang.Get(r, "messages.welcome", "name", user.Name),
})
```

For text that every page shows, such as your navigation, return the translated lines from the `share` function in `bootstrap/app.go`, and set your [root view](inertia.md#the-root-view)'s `lang` attribute with `{{locale}}`. The lines are in the request's locale when your locale middleware runs [before `inertia.Middleware`](#changing-the-locale-of-a-request):

```go
func share(r *web.Request) (inertia.Props, error) {
	return inertia.Props{
		"name": config.From(r).App.Name,
		"nav": map[string]string{
			"home":     lang.Get(r, "messages.nav.home"),
			"settings": lang.Get(r, "messages.nav.settings"),
		},
	}, nil
}
```

<a name="testing"></a>
## Testing

A test that sends a request translates as your application does, so a test can choose the locale the way your users do, such as through the session that the `SetLocale` middleware reads:

```go
func TestTheWelcomePageSpeaksSpanish(t *testing.T) {
	client := tests.New(t)

	client.WithSession(map[string]any{"locale": "es"}).
		Get("/").
		AssertSee("Bienvenido")
}
```

To call `lang.Get` or render a view in a test without a request, attach the locale to the client's context: `lang.Get(lang.WithLocale(client.Context(), "es"), "messages.welcome")`.
