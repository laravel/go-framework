# Localization

- [Introduction](#introduction)
- [Configuration](#configuration)
    - [The application locale](#the-application-locale)
    - [The request locale](#the-request-locale)
- [Defining translations](#defining-translations)
    - [JSON translations](#json-translations)
    - [Group files](#group-files)
- [Retrieving translations](#retrieving-translations)
    - [Replacing placeholders](#replacing-placeholders)
    - [Plurals](#plurals)
    - [Fallbacks](#fallbacks)
- [Package translations](#package-translations)
- [Testing translations](#testing-translations)

<a name="introduction"></a>
## Introduction

The `lang` package translates messages into the language a request asks for. It reads the same `lang` files that Laravel for PHP reads, so the translations you already have work without a rewrite. Install the translator as a package and call `lang.Get` or `lang.Choice` from a handler, job, or command:

```go
import (
	laravel "go.laravel.com"
	"go.laravel.com/lang"
)

func Options() laravel.Options {
	return laravel.Options{
		Packages: []laravel.Package{lang.New()},
	}
}
```

```go
func Show(r *web.Request) *web.Response {
	return web.Text(lang.Get(r.Context(), "messages.welcome"))
}
```

<a name="configuration"></a>
## Configuration

<a name="the-application-locale"></a>
### The application locale

The translator reads two settings from the environment. `APP_LOCALE` is the language the application translates into by default, and `APP_FALLBACK_LOCALE` is the language to check when a key is missing. Both default to `en`:

```ini
APP_LOCALE=en
APP_FALLBACK_LOCALE=en
```

To change a setting in code instead, pass a function to `lang.New`. The function runs after the environment is read and before the lang files are loaded:

```go
Packages: []laravel.Package{
	lang.New(func(cfg *lang.Config) {
		cfg.Fallback = "en_GB"
	}),
},
```

By default, the translator reads files from the `lang` directory beneath the application's base path. Set `Config.Path` to load them from somewhere else, such as a directory outside the application:

```go
lang.New(func(cfg *lang.Config) {
	cfg.Path = "/srv/translations"
}),
```

<a name="the-request-locale"></a>
### The request locale

A request may translate into a different language than the application's default, such as the language a visitor picked. Set it on the request's context with `lang.WithLocale`, typically from middleware:

```go
func Locale(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		locale := r.URL.Query().Get("lang")
		if locale == "" {
			locale = "en"
		}

		next.ServeHTTP(w, r.WithContext(lang.WithLocale(r.Context(), locale)))
	})
}
```

`lang.WithLocale` changes only the context it returns. It does not read a session or a user column, so how an application remembers a language stays in the application. `lang.Locale` returns the language a context translates into:

```go
locale := lang.Locale(r.Context()) // en, lv, zh_HK, ...
```

<a name="defining-translations"></a>
## Defining translations

<a name="json-translations"></a>
### JSON translations

A file named `lang/{locale}.json` holds translations whose keys are the text to translate. Laravel uses these for short interface strings:

```json
{
    "I love programming.": "I love programming.",
    "Hello :name": "Hello :name"
}
```

Retrieve one with the key exactly as it appears in the file:

```go
lang.Get(r.Context(), "I love programming.")
```

<a name="group-files"></a>
### Group files

A file named `lang/{locale}/{group}.json` holds a group of related lines. Like a PHP array file in Laravel, it is keyed by the item, and the group name prefixes the key you pass to `lang.Get`:

```json
{
    "welcome": "Welcome to the application",
    "apples": "{0} No apples|[1,1] :count apple|[2,*] :count apples"
}
```

The file above is `lang/en/messages.json`, so its lines are `messages.welcome` and `messages.apples`:

```go
lang.Get(r.Context(), "messages.welcome")
```

A group file may also key its lines by the full dotted key, which keeps existing translations working unchanged:

```json
{
    "messages.welcome": "Welcome to the application"
}
```

<a name="retrieving-translations"></a>
## Retrieving translations

Call `lang.Get` for a single line and `lang.Choice` for a plural. Both take the context, the key, and a map of replacements. `lang.Get` returns the key itself when no line exists, which makes a missing translation easy to spot:

```go
lang.Get(r.Context(), "messages.welcome", nil)                  // Welcome to the application
lang.Get(r.Context(), "messages.missing", nil)                  // messages.missing
```

<a name="replacing-placeholders"></a>
### Replacing placeholders

Pass a map to replace `:name` placeholders. The translator replaces three casings of each name, matching Laravel: `:name` with the value, `:Name` with the value's first letter capitalized, and `:NAME` with the value uppercased:

```go
line := lang.Get(r.Context(), "messages.welcome_name", map[string]string{
	"name": "taylor",
})

// Welcome, Taylor
```

Longer names replace first, and replacements are atomic. A value that contains another placeholder's text is left alone:

```go
lang.Get(r.Context(), "Hello :foo!", map[string]string{
	"foo": "baz:bar",
	"bar": "abcdef",
})

// Hello baz:bar!
```

<a name="plurals"></a>
### Plurals

`lang.Choice` selects the form that matches a count and replaces `:count` for you. A line separates its forms with `|`:

```json
{
    "apples": "one apple|many apples"
}
```

```go
lang.Choice(r.Context(), "messages.apples", 1, nil) // one apple
lang.Choice(r.Context(), "messages.apples", 5, nil) // many apples
```

When a language needs more than two forms, separate each with `|`. The translator uses the same per-language plural rules as Laravel, so Russian and Polish use three forms while Chinese uses one:

```json
{
    "files": "файл|файла|файлов"
}
```

A line may also name an explicit range with `{n}`, `[a,b]`, or `[a,*]`. An explicit range wins before the language's plural rule, so it can cover cases such as zero:

```json
{
    "apples": "{0} No apples|[1,1] :count apple|[2,*] :count apples"
}
```

```go
lang.Choice(r.Context(), "messages.apples", 0, nil) // No apples
lang.Choice(r.Context(), "messages.apples", 1, nil) // 1 apple
lang.Choice(r.Context(), "messages.apples", 5, nil) // 5 apples
```

To format the count itself, such as with thousands separators, set `count` in the replacements. The translator uses your value instead of the number:

```go
lang.Choice(r.Context(), "messages.apples", 1234, map[string]string{
	"count": "1,234",
})

// 1,234 apples
```

<a name="fallbacks"></a>
### Fallbacks

When a key is missing from the request's language, the translator checks `APP_FALLBACK_LOCALE` before returning the key. If the fallback language supplies the line, its plural rule applies too, so a fallback line is read the way that language would read it.

<a name="package-translations"></a>
## Package translations

A package can ship its own translations under a namespace, like Laravel's `loadTranslationsFrom`. Implement `lang.Source` on a value the package registers as a service. `Translations` maps each namespace to the package's lang files:

```go
type Billing struct {
	lang embed.FS
}

func (b *Billing) Translations() map[string]fs.FS {
	return map[string]fs.FS{"billing": b.lang}
}

func (b *Billing) Register(app *laravel.Registrar) error {
	app.Services(b)

	return nil
}
```

Keys in the namespace use `namespace::group.key`:

```go
lang.Get(r.Context(), "billing::messages.paid", map[string]string{"number": "123"})

// Invoice 123 paid
```

The files under the namespace use the same layout as the application's `lang` directory, so `lang/en/messages.json` inside it holds `messages.paid`.

<a name="testing-translations"></a>
## Testing translations

Tests call the translator with the context that `laraveltest` provides, so they read the test application's env and lang files:

```go
func TestWelcome(t *testing.T) {
	client := newApp(t)

	if got := lang.Get(client.Context(), "messages.welcome"); got != "Welcome to the application" {
		t.Fatalf("got %q", got)
	}
}
```

Point `Config.Path` at a fixture directory in tests, or set `APP_BASE_PATH` to a fixture application so the default `lang` directory resolves inside it. Use `lang.WithLocale(client.Context(), "ru")` to test another language without changing the application's default.
