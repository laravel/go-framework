// Package lang translates the text an application shows into the language of
// each request, job, or email.
//
// Each language has a JSON file in the application's lang directory, such as
// lang/es.json, that maps English text to its translation:
//
//	{
//		"Dashboard": "Tablero",
//		"Welcome back, :name!": "¡Bienvenido de nuevo, :name!"
//	}
//
// [Get] translates text, and [Choice] translates text whose wording depends on
// a number. The English text is the key, so text without a translation still
// reads as written:
//
//	title := lang.Get(r, "Dashboard")
//	greeting := lang.Get(r, "Welcome back, :name!", "name", user.Name)
//	comments := lang.Choice(r, count, ":count comment", ":count comments")
//
// The context carries the language, which starts as APP_LOCALE. A middleware
// changes it for one request with [WithLocale]:
//
//	func Localize(r *web.Request, next web.Next) *web.Response {
//		return next(r.WithContext(lang.WithLocale(r, r.PreferredLocale())))
//	}
package lang

import (
	"context"

	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/translations"
	"go.laravel.com/numeric"
)

// Number is a type that [Choice] counts by.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64 | numeric.Decimal
}

// Localized is a recipient, such as a user, who prefers a language. Laravel
// writes the emails and notifications it sends the recipient in that
// language. Return an empty string for a recipient without a preference:
//
//	func (u User) PreferredLocale() string { return u.Locale }
type Localized interface {
	PreferredLocale() string
}

// Get translates text, which is in English, into ctx's language. Pass the
// value of each :name placeholder as a name and value pair:
//
//	lang.Get(r, "Welcome back, :name!", "name", user.Name)
//
// A placeholder that starts with a capital, such as :Name, capitalizes the
// value's first letter, and one in capitals, such as :NAME, capitalizes all of
// it. A placeholder without a value stays as written.
//
// When the language has no translation, Get looks in the language without its
// region, so pt_BR reads pt, then in APP_FALLBACK_LOCALE, and then uses text.
//
// Get panics if ctx does not carry an application scope, or if pairs isn't
// made of names and values.
func Get(ctx context.Context, text string, pairs ...any) string {
	application(ctx, "lang.Get")
	translated, err := translations.Get(ctx, text, pairs...)
	if err != nil {
		panic("lang.Get: " + err.Error())
	}

	return translated
}

// Choice translates a text whose wording depends on count, and fills in its
// :count placeholder. Pass the English singular and plural. The plural is the
// key of the translation:
//
//	lang.Choice(r, count, ":count comment", ":count comments")
//	lang.Choice(r, count, ":name left :count comment", ":name left :count comments", "name", user.Name)
//
// The language's file gives the forms that the language needs, named after the
// plural categories zero, one, two, few, many, and other. A form such as =0 is
// for that number alone, and other stands in for a missing form:
//
//	{
//		":count comments": {
//			"=0": "Žádné komentáře",
//			"one": ":count komentář",
//			"few": ":count komentáře",
//			"other": ":count komentářů"
//		}
//	}
//
// To format the number, pass your own count, such as "count", "1,204".
//
// Choice panics under the same conditions as [Get].
func Choice[N Number](ctx context.Context, count N, singular, plural string, pairs ...any) string {
	application(ctx, "lang.Choice")
	translated, err := translations.Choice(ctx, count, singular, plural, pairs...)
	if err != nil {
		panic("lang.Choice: " + err.Error())
	}

	return translated
}

// Locale returns ctx's language, such as es or pt_BR: the one that
// [WithLocale] chose, or APP_LOCALE. Locale panics if ctx does not carry an
// application scope.
func Locale(ctx context.Context) string {
	return application(ctx, "lang.Locale").Locale(ctx)
}

// WithLocale returns a copy of ctx whose language is locale, such as es or
// pt_BR. Background work, queued jobs, and workflows started with the returned
// context run in that language too.
//
// An empty locale returns ctx unchanged, so you may pass the setting of a user
// who hasn't chosen a language.
func WithLocale(ctx context.Context, locale string) context.Context {
	return translations.WithLocale(ctx, locale)
}

func application(ctx context.Context, function string) *translations.Set {
	return scope.Get[interface{ Translations() *translations.Set }](ctx, function).Translations()
}
