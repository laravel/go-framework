// Package lang translates your application's text into the language of each
// request, from translation files that you supply as laravel.Options.Lang.
//
// [Get] returns the translation of a line, filling in its :name
// placeholders, and [Choice] picks the form of a line that suits a count:
//
//	lang.Get(r, "messages.welcome", "name", user.Name) // "Bienvenido, Taylor"
//	lang.Choice(r, "messages.apples", 3)                 // "3 manzanas"
//
// The language is the locale that [WithLocale] attaches to the context, such
// as in a middleware, and APP_LOCALE otherwise. A group's line that the locale
// doesn't translate, such as messages.welcome, comes from APP_FALLBACK_LOCALE,
// and a key that no file translates is returned as it is.
package lang

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/str"
)

// Translator holds the lines of an application's translation files, by
// locale. Laravel builds one with [New] when the application starts, and the
// package's functions find it through their context.
type Translator struct {
	// json holds the lines of each locale's <locale>.json file, keyed by
	// their text in the default language.
	json map[string]map[string]string
	// groups holds the lines of each locale's <locale>/<group>.json files,
	// keyed by the group and the line's path within it, such as
	// messages.nav.home.
	groups map[string]map[string]string
}

// New reads the translation files at the root of files, which may be nil:
//
//   - es.json holds lines keyed by their text in the default language, such
//     as {"I love programming.": "Me encanta programar."}.
//   - es/messages.json holds the messages group, whose lines are found by
//     keys such as messages.welcome. Objects nest lines, so the key of
//     {"nav": {"home": "Inicio"}} is messages.nav.home. A group may sit in a
//     directory, so es/admin/users.json holds the lines of admin/users.title.
//
// Every value must be a string. New ignores files that don't end in .json,
// and returns an error naming each file that it can't read.
func New(files fs.FS) (*Translator, error) {
	t := &Translator{json: map[string]map[string]string{}, groups: map[string]map[string]string{}}
	if files == nil {
		return t, nil
	}

	var errs []error
	walkErr := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) != ".json" {
			return err
		}
		locale, group, grouped := strings.Cut(strings.TrimSuffix(name, ".json"), "/")
		switch {
		case !grouped:
			errs = append(errs, t.readLines(files, name, locale))
		case strings.Contains(group, "."):
			errs = append(errs, fmt.Errorf("lang: %s isn't a translation file: name a group's file without dots, as in %s/<group>.json", name, locale))
		default:
			errs = append(errs, t.readGroup(files, name, locale, group))
		}

		return nil
	})
	if walkErr != nil {
		errs = append(errs, fmt.Errorf("lang: can't read the translation files: %w", walkErr))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return t, nil
}

// readLines reads the <locale>.json file name into t.json.
func (t *Translator) readLines(files fs.FS, name, locale string) error {
	var lines map[string]any
	if err := decode(files, name, &lines); err != nil {
		return err
	}
	t.json[locale] = make(map[string]string, len(lines))
	// The keys are sorted, so the same file always reports the same error.
	for _, text := range slices.Sorted(maps.Keys(lines)) {
		line, ok := lines[text].(string)
		if !ok {
			return notText(name, text, lines[text], "give each text its translation as a string, and nest lines only in a group's file")
		}
		t.json[locale][text] = line
	}

	return nil
}

// readGroup reads the <locale>/<group>.json file name into t.groups.
func (t *Translator) readGroup(files fs.FS, name, locale, group string) error {
	var lines map[string]any
	if err := decode(files, name, &lines); err != nil {
		return err
	}
	if t.groups[locale] == nil {
		t.groups[locale] = map[string]string{}
	}

	return flatten(t.groups[locale], name, group, "", lines)
}

// decode reads the JSON file name into v.
func decode(files fs.FS, name string, v any) error {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return fmt.Errorf("lang: %w", err)
	}
	// Editors on Windows may start a file with a byte order mark, which
	// JSON doesn't allow.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("lang: %s doesn't parse: %w", name, err)
	}

	return nil
}

// flatten adds the lines of object, which the group's file name holds under
// prefix, to lines. Each line's key is the group and its path in the file.
func flatten(lines map[string]string, name, group, prefix string, object map[string]any) error {
	// The keys are sorted, so the same file always reports the same error.
	for _, key := range slices.Sorted(maps.Keys(object)) {
		within := prefix + key
		switch value := object[key].(type) {
		case string:
			// A key may hold a dot itself, so {"nav.home": ...} and
			// {"nav": {"home": ...}} would give the same line.
			if _, taken := lines[group+"."+within]; taken {
				return fmt.Errorf("lang: %s has %s twice: keep one of them", name, within)
			}
			lines[group+"."+within] = value
		case map[string]any:
			if err := flatten(lines, name, group, within+".", value); err != nil {
				return err
			}
		default:
			return notText(name, within, value, "give each line a string, or an object of lines")
		}
	}

	return nil
}

// notText returns the error for the file name, which sets key to value, a
// value that isn't a string. remedy says what to do instead.
func notText(name, key string, value any, remedy string) error {
	text, _ := json.Marshal(value)

	return fmt.Errorf("lang: %s sets %s to %s, which isn't a string: %s", name, key, text, remedy)
}

// application is the part of the application scope that the package reads.
type application interface {
	Config() *config.Config
	Translator() *Translator
}

// translator returns the translator of the application in ctx, the locale
// to translate into, and the fallback locale. function names the exported
// function that needed them, for the panic.
func translator(ctx context.Context, function string) (*Translator, string, string) {
	app := scope.Get[application](ctx, function)
	settings := app.Config().App
	locale, _ := ctx.Value(localeKey{}).(string)

	return app.Translator(), cmp.Or(locale, settings.Locale), settings.FallbackLocale
}

// line returns the line for key in locale, or in fallback when locale has
// none, and key itself when neither has one. As in Laravel, a line from a
// <locale>.json file doesn't fall back, and an empty one returns key.
func (t *Translator) line(key, locale, fallback string) string {
	if line, ok := t.json[locale][key]; ok {
		return cmp.Or(line, key)
	}
	if line, ok := t.groups[locale][key]; ok {
		return line
	}
	if line, ok := t.groups[fallback][key]; ok {
		return line
	}

	return key
}

// has reports whether locale's own files have a line for key.
func (t *Translator) has(key, locale string) bool {
	_, inJSON := t.json[locale][key]
	_, inGroup := t.groups[locale][key]

	return inJSON || inGroup
}

// Get returns the translation of key into the locale of ctx, with its
// placeholders filled in. Pass the values of the placeholders as names and
// values in pairs, where a pointer shows what it points to and nil shows
// nothing. A :name placeholder takes its value as it is, :Name takes it with
// its first letter in upper case, and :NAME takes it in upper case:
//
//	// es/messages.json: {"welcome": "Bienvenido, :name"}
//	lang.Get(r, "messages.welcome", "name", user.Name) // "Bienvenido, Taylor"
//
// When the locale has no line for key, Get uses the fallback locale's line for
// a group key such as messages.welcome, then key itself, so a line keyed by
// its text, such as lang.Get(r, "I love programming."), shows in the default
// language until you translate it.
//
// Get panics if ctx does not carry an application scope, or if replace doesn't
// hold names and values in pairs, since a missing value is a mistake in the
// code that calls it.
func Get(ctx context.Context, key string, replace ...any) string {
	t, locale, fallback := translator(ctx, "lang.Get")

	return fill(t.line(key, locale, fallback), pairs("lang.Get", replace))
}

// Choice returns the form of key's translation that suits count, with its
// placeholders filled in as [Get] fills them. A translation separates its
// forms with |, and starts a form with {n} to choose it for a count of n, or
// with [from,to] for a count from from to to, where * leaves a side open:
//
//	// en/messages.json: {"apples": "{0} No apples|[1,19] Some apples|[20,*] Many apples"}
//	lang.Choice(r, "messages.apples", 5) // "Some apples"
//
// Otherwise, Choice picks the form by the plural rules of the line's language,
// as Laravel does: English and similar languages give the singular first and
// the plural second, while Russian, Arabic, and others take more forms in the
// order Laravel's translation files use. A :count placeholder takes count
// unless replace sets it:
//
//	// ru/messages.json: {"apples": ":count яблоко|:count яблока|:count яблок"}
//	lang.Choice(r, "messages.apples", 5) // "5 яблок"
//
// Choice panics if ctx does not carry an application scope, or if replace
// doesn't hold names and values in pairs.
func Choice(ctx context.Context, key string, count int, replace ...any) string {
	t, locale, fallback := translator(ctx, "lang.Choice")
	values := pairs("lang.Choice", replace)
	if !slices.ContainsFunc(values, func(r replacement) bool { return r.name == "count" }) {
		values = append(values, replacement{"count", strconv.Itoa(count)})
	}
	// The forms follow the rules of the language that translates key.
	if !t.has(key, locale) {
		locale = fallback
	}

	return fill(choose(t.line(key, locale, fallback), count, locale), values)
}

// Locale returns the locale of ctx: the locale that [WithLocale] attached to
// it, or APP_LOCALE. Locale panics if ctx does not carry an application scope.
func Locale(ctx context.Context) string {
	_, locale, _ := translator(ctx, "lang.Locale")

	return locale
}

type localeKey struct{}

// WithLocale returns a copy of ctx whose locale is locale, so the package's
// functions translate into it. An empty locale leaves APP_LOCALE in effect.
// Set the locale of a request in a middleware, such as from the user's
// settings, so the handler and the views it renders translate into it:
//
//	func SetLocale(r *web.Request, next web.Next) *web.Response {
//		locale, _ := r.Session().Value[string]("locale")
//
//		return next(r.WithContext(lang.WithLocale(r, locale)))
//	}
//
// A job doesn't receive the locale of the request that dispatched it, so store
// the locale in a field of the job and call WithLocale in its Handle method.
func WithLocale(ctx context.Context, locale string) context.Context {
	return context.WithValue(ctx, localeKey{}, locale)
}

// replacement is the value of a line's :name placeholder.
type replacement struct {
	name, value string
}

// pairs returns the names and values in replace, in order. It panics, naming
// function, if replace doesn't hold names and values in pairs.
func pairs(function string, replace []any) []replacement {
	if len(replace)%2 != 0 {
		panic(fmt.Sprintf("%s: give the replacements as names and values in pairs, but there are %d values", function, len(replace)))
	}
	values := make([]replacement, 0, len(replace)/2)
	for i := 0; i < len(replace); i += 2 {
		name, ok := replace[i].(string)
		if !ok {
			panic(fmt.Sprintf("%s: the replacement name %v isn't a string", function, replace[i]))
		}
		values = append(values, replacement{name, text(replace[i+1])})
	}

	return values
}

// text returns value as a placeholder shows it: nil and a nil pointer as "", a
// pointer as what it points to, and anything else as fmt.Sprint formats it.
func text(value any) string {
	for {
		v := reflect.ValueOf(value)
		if !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
			return ""
		}
		switch value.(type) {
		case fmt.Stringer, error:
			return fmt.Sprint(value)
		}
		if v.Kind() != reflect.Pointer {
			return fmt.Sprint(value)
		}
		value = v.Elem().Interface()
	}
}

// fill fills in the :name, :Name, and :NAME placeholders of line with values.
// As in Laravel, a later value wins over an earlier one for the same
// placeholder, the longest placeholder wins at each position, and a value
// that holds a placeholder stays as it is.
func fill(line string, values []replacement) string {
	if len(values) == 0 {
		return line
	}
	placeholders := make(map[string]string, 3*len(values))
	for _, r := range values {
		placeholders[":"+str.UpperFirst(r.name)] = str.UpperFirst(r.value)
		placeholders[":"+strings.ToUpper(r.name)] = strings.ToUpper(r.value)
		placeholders[":"+r.name] = r.value
	}

	return str.Swap(line, placeholders)
}
