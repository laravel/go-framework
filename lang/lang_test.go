package lang_test

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/lang"
	"go.laravel.com/laraveltest"
)

// files are the translation files of the tests' application.
func files() fstest.MapFS {
	return fstest.MapFS{
		"en/messages.json": {Data: []byte(`{
			"welcome": "Welcome, :name",
			"greeting": "Hello :name, :Name, :NAME",
			"only_english": "Only in English",
			"items": ":count item|:count items",
			"apples": "{0} No apples|[1,19] Some apples|[20,*] Many apples",
			"nav": {"home": "Home"}
		}`)},
		"en.json":             {Data: []byte(`{"Only in the English file": "From en.json"}`)},
		"en/admin/users.json": {Data: []byte(`{"title": "Users"}`)},
		"es/messages.json": {Data: []byte(`{
			"welcome": "Bienvenido, :name",
			"empty": "",
			"nav": {"home": "Inicio"}
		}`)},
		// Editors on Windows may save a file with a byte order mark.
		"es.json":          {Data: []byte("\xef\xbb\xbf" + `{"I love programming.": "Me encanta programar.", "Untranslated": ""}`)},
		"ru/messages.json": {Data: []byte(`{"apples": ":count яблоко|:count яблока|:count яблок", "pair": "one|two"}`)},
		"ru.json":          {Data: []byte(`{"Apples": "яблоко|яблока|яблок"}`)},
		"README.md":        {Data: []byte("Translation files")},
	}
}

// app returns the context of an application with the tests' translation
// files, whose APP_LOCALE is locale.
func app(t *testing.T, locale string) context.Context {
	t.Helper()
	cfg := laraveltest.Config()
	cfg.App.Locale = locale

	return laraveltest.New(t, laravel.Options{Config: cfg, Lang: files()}).Context()
}

func TestGetTranslatesIntoTheLocale(t *testing.T) {
	ctx := app(t, "en")
	es := lang.WithLocale(ctx, "es")
	tests := []struct {
		name    string
		ctx     context.Context
		key     string
		replace []any
		want    string
	}{
		{"a group's line", ctx, "messages.welcome", []any{"name", "Taylor"}, "Welcome, Taylor"},
		{"a nested line", ctx, "messages.nav.home", nil, "Home"},
		{"a line of a group in a directory", ctx, "admin/users.title", nil, "Users"},
		{"a line in the locale WithLocale sets", es, "messages.welcome", []any{"name", "Taylor"}, "Bienvenido, Taylor"},
		{"a nested line in the locale", es, "messages.nav.home", nil, "Inicio"},
		{"a line keyed by its text", es, "I love programming.", nil, "Me encanta programar."},
		{"a group's line from the fallback locale", es, "messages.only_english", nil, "Only in English"},
		{"an empty line keyed by its text, as its key", es, "Untranslated", nil, "Untranslated"},
		{"an empty group line, as it is", es, "messages.empty", nil, ""},
		{"a line keyed by its text in the fallback locale only, as its key", es, "Only in the English file", nil, "Only in the English file"},
		{"a missing line, as its key", es, "messages.missing", nil, "messages.missing"},
		{"a missing text, filled in", es, "Hello :name", []any{"name", "Taylor"}, "Hello Taylor"},
		{"a locale without files, from the fallback locale", lang.WithLocale(ctx, "pt_BR"), "messages.nav.home", nil, "Home"},
	}
	for _, test := range tests {
		if got := lang.Get(test.ctx, test.key, test.replace...); got != test.want {
			t.Errorf("%s: Get(%q, %v) = %q, want %q", test.name, test.key, test.replace, got, test.want)
		}
	}
}

func TestGetTranslatesIntoAppLocale(t *testing.T) {
	ctx := app(t, "es")
	if got := lang.Get(ctx, "messages.nav.home"); got != "Inicio" {
		t.Errorf("Get with APP_LOCALE=es = %q, want %q", got, "Inicio")
	}
	if got := lang.Get(lang.WithLocale(ctx, ""), "messages.nav.home"); got != "Inicio" {
		t.Errorf("Get after WithLocale(\"\") with APP_LOCALE=es = %q, want %q", got, "Inicio")
	}
	if got := lang.Locale(ctx); got != "es" {
		t.Errorf("Locale with APP_LOCALE=es = %q, want %q", got, "es")
	}
	if got := lang.Locale(lang.WithLocale(ctx, "pt_BR")); got != "pt_BR" {
		t.Errorf("Locale after WithLocale(pt_BR) = %q, want %q", got, "pt_BR")
	}
}

func TestGetFillsInPlaceholders(t *testing.T) {
	ctx := app(t, "en")
	tests := []struct {
		name    string
		key     string
		replace []any
		want    string
	}{
		{"in the case of each placeholder", "messages.greeting", []any{"name", "émile zola"}, "Hello émile zola, Émile zola, ÉMILE ZOLA"},
		{"with values of any type", ":count items", []any{"count", 3}, "3 items"},
		{"with nil as nothing", "Hello :name!", []any{"name", nil}, "Hello !"},
		{"with a pointer as what it points to", "Hello :name!", []any{"name", new("Taylor")}, "Hello Taylor!"},
		{"with a nil pointer as nothing", "Hello :name!", []any{"name", (*string)(nil)}, "Hello !"},
		{"with a nil pointer to a Stringer as nothing", "Hello :name!", []any{"name", (*time.Time)(nil)}, "Hello !"},
		{"with a pointer's own String method", "Hello :name!", []any{"name", &stringer{"Taylor"}}, "Hello <Taylor>!"},
		{"with the later of two values", ":name", []any{"name", "Taylor", "name", "Abigail"}, "Abigail"},
		{"with the longest placeholder", ":name and :names", []any{"name", "one", "names", "many"}, "one and many"},
		{"once, leaving placeholders in values", ":a :b", []any{"a", ":b", "b", "x"}, ":b x"},
		{"leaving unknown placeholders", "Hello :name", []any{"other", "x"}, "Hello :name"},
	}
	for _, test := range tests {
		if got := lang.Get(ctx, test.key, test.replace...); got != test.want {
			t.Errorf("%s: Get(%q, %v) = %q, want %q", test.name, test.key, test.replace, got, test.want)
		}
	}
}

func TestChoicePicksTheFormThatSuitsTheCount(t *testing.T) {
	ctx := app(t, "en")
	ru := lang.WithLocale(ctx, "ru")
	tests := []struct {
		name    string
		ctx     context.Context
		key     string
		count   int
		replace []any
		want    string
	}{
		{"the singular", ctx, "messages.items", 1, nil, "1 item"},
		{"the plural", ctx, "messages.items", 2, nil, "2 items"},
		{"the plural of none", ctx, "messages.items", 0, nil, "0 items"},
		{"a count that replace sets", ctx, "messages.items", 2, []any{"count", "two"}, "two items"},
		{"an exact condition", ctx, "messages.apples", 0, nil, "No apples"},
		{"a range's start", ctx, "messages.apples", 1, nil, "Some apples"},
		{"a range's end", ctx, "messages.apples", 19, nil, "Some apples"},
		{"an open range", ctx, "messages.apples", 1000, nil, "Many apples"},
		{"Russian's first form", ru, "messages.apples", 21, nil, "21 яблоко"},
		{"Russian's second form", ru, "messages.apples", 3, nil, "3 яблока"},
		{"Russian's third form", ru, "messages.apples", 11, nil, "11 яблок"},
		{"the fallback locale's line by its rules", ru, "messages.items", 5, nil, "5 items"},
		{"the first form when the rule picks a missing one", ru, "messages.pair", 5, nil, "one"},
		{"a line keyed by its text, by its locale's rules", ru, "Apples", 5, nil, "яблок"},
		{"a missing line, as its key", ctx, "messages.missing", 2, nil, "messages.missing"},
		{"a text with conditions", ctx, "{0} Nothing|[1,*] :count things", 4, nil, "4 things"},
		{"a condition open at its start", ctx, "[*,0] None|[1,*] Some", -2, nil, "None"},
		{"a condition with decimals", ctx, "[0,1.5] Few|[2,*] Many", 1, nil, "Few"},
		{"a count too precise for a float", ctx, "{9007199254740993} Exact|Other", 9007199254740992, nil, "Other"},
		{"a range too precise for a float", ctx, "[9007199254740993,*] Over|Under", 9007199254740992, nil, "Under"},
		{"a condition's form, trimmed", ctx, "{1}  One \n|Other", 1, nil, "One"},
		{"a form over lines", ctx, "{1} One\nline|Other", 1, nil, "One\nline"},
		{"a form by its position, without its condition", ctx, "{0}None|{1}One|Many", 7, nil, "One"},
		{"the first of one form", ctx, "Apples", 5, nil, "Apples"},
	}
	for _, test := range tests {
		if got := lang.Choice(test.ctx, test.key, test.count, test.replace...); got != test.want {
			t.Errorf("%s: Choice(%q, %d, %v) = %q, want %q", test.name, test.key, test.count, test.replace, got, test.want)
		}
	}
}

func TestChoiceFollowsLaravelsPluralRules(t *testing.T) {
	tests := []struct {
		locale string
		counts map[int]string
	}{
		{"en", map[int]string{0: "1", 1: "0", 2: "1", -1: "0"}},
		{"pt_BR", map[int]string{0: "1", 1: "0", 2: "1"}},
		{"pt-BR", map[int]string{0: "1", 1: "0", 2: "1"}},
		{"he", map[int]string{1: "0", 2: "1"}},
		{"fr", map[int]string{0: "0", 1: "0", 2: "1"}},
		{"ja", map[int]string{1: "0", 5: "0"}},
		{"ru", map[int]string{1: "0", 2: "1", 5: "2", 11: "2", 12: "2", 14: "2", 21: "0", 22: "1", 111: "2", -21: "0", math.MinInt: "2"}},
		{"cs", map[int]string{1: "0", 3: "1", 5: "2"}},
		{"ga", map[int]string{1: "0", 2: "1", 3: "2"}},
		{"lt", map[int]string{1: "0", 2: "1", 10: "2", 11: "2", 12: "2", 21: "0"}},
		{"sl", map[int]string{1: "0", 2: "1", 3: "2", 4: "2", 5: "3", 101: "0"}},
		{"mk", map[int]string{1: "0", 11: "0", 2: "1"}},
		{"mt", map[int]string{1: "0", 0: "1", 2: "1", 10: "1", 11: "2", 20: "3"}},
		{"lv", map[int]string{0: "0", 1: "1", 11: "2", 21: "1"}},
		{"pl", map[int]string{1: "0", 2: "1", 5: "2", 12: "2", 22: "1"}},
		{"cy", map[int]string{1: "0", 2: "1", 3: "3", 8: "2", 11: "2"}},
		{"ro", map[int]string{0: "1", 1: "0", 19: "1", 20: "2", 101: "1"}},
		{"ar", map[int]string{0: "0", 1: "1", 2: "2", 3: "3", 10: "3", 11: "4", 100: "5", math.MinInt: "5"}},
		{"xx", map[int]string{0: "0", 3: "0"}},
	}
	forms := fstest.MapFS{}
	for _, test := range tests {
		forms[test.locale+"/plural.json"] = &fstest.MapFile{Data: []byte(`{"forms": "0|1|2|3|4|5"}`)}
	}
	ctx := laraveltest.New(t, laravel.Options{Lang: forms}).Context()

	for _, test := range tests {
		for count, want := range test.counts {
			if got := lang.Choice(lang.WithLocale(ctx, test.locale), "plural.forms", count); got != want {
				t.Errorf("%s: Choice of %d picked form %s, want %s", test.locale, count, got, want)
			}
		}
	}
}

func TestNewReportsTheFilesItCantRead(t *testing.T) {
	_, err := lang.New(fstest.MapFS{
		"de/messages.json":    {Data: []byte(`{"count": 1, "title": "Titel"}`)},
		"fr.json":             {Data: []byte(`{"nav": {"home": "Accueil"}}`)},
		"it/messages.json":    {Data: []byte(`{"nav.home": "Home", "nav": {"home": "Casa"}}`)},
		"nl/messages.json":    {Data: []byte(`{"title": "Titel",`)},
		"pt/messages.v2.json": {Data: []byte(`{}`)},
		"sv/messages.json":    {Data: []byte(`{"tags": ["a", "b"]}`)},
	})
	if err == nil {
		t.Fatal("New read files with mistakes without an error")
	}
	for _, want := range []string{
		"lang: de/messages.json sets count to 1, which isn't a string: give each line a string, or an object of lines",
		`lang: fr.json sets nav to {"home":"Accueil"}, which isn't a string: give each text its translation as a string, and nest lines only in a group's file`,
		"lang: it/messages.json has nav.home twice: keep one of them",
		"lang: nl/messages.json doesn't parse",
		"lang: pt/messages.v2.json isn't a translation file: name a group's file without dots, as in pt/<group>.json",
		`lang: sv/messages.json sets tags to ["a","b"], which isn't a string`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("New's error doesn't contain %q:\n%v", want, err)
		}
	}
}

func TestNewReportsAMissingDirectory(t *testing.T) {
	_, err := lang.New(os.DirFS(filepath.Join(t.TempDir(), "lang")))
	if want := "lang: can't read the translation files: "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("New of a missing directory = %v, want an error that starts %q", err, want)
	}
}

func TestAnApplicationWithoutFilesReturnsTheKey(t *testing.T) {
	ctx := laraveltest.New(t, laravel.Options{}).Context()
	if got := lang.Get(ctx, "messages.welcome", "name", "Taylor"); got != "messages.welcome" {
		t.Errorf("Get without translation files = %q, want %q", got, "messages.welcome")
	}
}

func TestTheFallbackLocaleIsAppFallbackLocale(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Locale, cfg.App.FallbackLocale = "ru", "es"
	ctx := laraveltest.New(t, laravel.Options{Config: cfg, Lang: files()}).Context()
	if got := lang.Get(ctx, "messages.nav.home"); got != "Inicio" {
		t.Errorf("Get with APP_LOCALE=ru and APP_FALLBACK_LOCALE=es = %q, want %q", got, "Inicio")
	}
}

func TestTheFunctionsPanicWithTheirName(t *testing.T) {
	ctx := app(t, "en")
	mistakes := [][]any{{"name"}, {1, "one"}}
	tests := []struct {
		name string
		call func()
		want string
	}{
		{"Get without the application", func() { lang.Get(t.Context(), "messages.welcome") }, "lang.Get needs the application's context"},
		{"Choice without the application", func() { lang.Choice(t.Context(), "messages.items", 1) }, "lang.Choice needs the application's context"},
		{"Locale without the application", func() { lang.Locale(t.Context()) }, "lang.Locale needs the application's context"},
		{"Get with a name without its value", func() { lang.Get(ctx, "messages.welcome", mistakes[0]...) }, "lang.Get: give the replacements as names and values in pairs, but there are 1 values"},
		{"Choice with a name that isn't a string", func() { lang.Choice(ctx, "messages.items", 1, mistakes[1]...) }, "lang.Choice: the replacement name 1 isn't a string"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			defer func() {
				if message, _ := recover().(string); !strings.HasPrefix(message, test.want) {
					t.Errorf("panicked with %q, want a panic that starts %q", message, test.want)
				}
			}()
			test.call()
		})
	}
}

// stringer formats itself with a method on its pointer.
type stringer struct{ name string }

func (s *stringer) String() string { return "<" + s.name + ">" }
