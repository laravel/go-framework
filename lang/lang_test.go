package lang_test

import (
	"io/fs"
	"os"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/lang"
	"go.laravel.com/laraveltest"
)

func newApp(t testing.TB, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{
			lang.New(func(cfg *lang.Config) {
				cfg.Path = "testdata/lang"
			}),
		},
	}, with...)
}

func billingApp(t testing.TB) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{
			lang.New(func(cfg *lang.Config) {
				cfg.Path = "testdata/lang"
			}),
		},
		Services: func(*config.Env, *laravel.App) any {
			return billing{}
		},
	})
}

type billing struct{}

func (billing) Translations() map[string]fs.FS {
	return map[string]fs.FS{"billing": os.DirFS("testdata/billing/lang")}
}

func expect(t testing.TB, got, want string) {
	t.Helper()

	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestGetReadsJSONTranslations(t *testing.T) {
	t.Parallel()

	client := newApp(t)

	expect(t, lang.Get(client.Context(), "Hello", nil), "Hello")
	expect(t, lang.Get(client.Context(), "HTML <b>bold</b>", nil), "HTML <b>bold</b>")
}

func TestGetReadsGroupFiles(t *testing.T) {
	t.Parallel()

	client := newApp(t)

	expect(t, lang.Get(client.Context(), "messages.welcome", nil), "Welcome to the application")

	// A group file may key its lines by the item alone, like a PHP array file.
	expect(t, lang.Get(client.Context(), "validation.required", map[string]string{"attribute": "name"}), "The name field is required.")
}

func TestGetReturnsTheKeyWhenMissing(t *testing.T) {
	t.Parallel()

	client := newApp(t)

	expect(t, lang.Get(client.Context(), "messages.unknown", nil), "messages.unknown")
	expect(t, lang.Get(client.Context(), "missing :name", map[string]string{"name": "Taylor"}), "missing Taylor")
}

func TestReplacementsMatchLaravelsCasing(t *testing.T) {
	t.Parallel()

	client := newApp(t)
	ctx := client.Context()

	expect(t, lang.Get(ctx, "Hello :name", map[string]string{"name": "Taylor"}), "Hello Taylor")
	expect(t, lang.Get(ctx, "Welcome, :Name", map[string]string{"name": "taylor"}), "Welcome, Taylor")
	expect(t, lang.Get(ctx, "Goodbye :NAME", map[string]string{"name": "taylor"}), "Goodbye TAYLOR")
}

func TestReplacementsUseTheLongestKeyFirst(t *testing.T) {
	t.Parallel()

	client := newApp(t)
	ctx := client.Context()

	expect(t, lang.Get(ctx, "breeze :foo :foobar", map[string]string{"foo": "bar", "foobar": "taylor"}), "breeze bar taylor")
	expect(t, lang.Get(ctx, "breeze :foo :foobar", map[string]string{"foo": "foo bar baz", "foobar": "taylor"}), "breeze foo bar baz taylor")
}

func TestReplacementsAreAtomic(t *testing.T) {
	t.Parallel()

	client := newApp(t)

	expect(t, lang.Get(client.Context(), "Hello :foo!", map[string]string{"foo": "baz:bar", "bar": "abcdef"}), "Hello baz:bar!")
}

func TestGetFallsBackToTheFallbackLocale(t *testing.T) {
	t.Parallel()

	client := newApp(t, laraveltest.Env(map[string]string{"APP_LOCALE": "lv"}))
	ctx := client.Context()

	expect(t, lang.Get(ctx, "messages.only_lv", nil), "Sveiki")
	expect(t, lang.Get(ctx, "messages.welcome", nil), "Welcome to the application")
}

func TestLocaleComesFromTheEnvironment(t *testing.T) {
	t.Parallel()

	client := newApp(t, laraveltest.Env(map[string]string{"APP_LOCALE": "lv"}))

	expect(t, lang.Locale(client.Context()), "lv")
}

func TestWithLocaleOverridesTheRequestLocale(t *testing.T) {
	t.Parallel()

	client := newApp(t)
	ctx := lang.WithLocale(client.Context(), "lv")

	expect(t, lang.Locale(ctx), "lv")
	expect(t, lang.Get(ctx, "messages.only_lv", nil), "Sveiki")
	expect(t, lang.Get(ctx, "messages.welcome", nil), "Welcome to the application")
}

func TestChoiceSelectsExplicitConditions(t *testing.T) {
	t.Parallel()

	client := newApp(t)
	ctx := client.Context()

	expect(t, lang.Choice(ctx, "messages.apple", 0, nil), "No apples")
	expect(t, lang.Choice(ctx, "messages.apple", 1, nil), "1 apple")
	expect(t, lang.Choice(ctx, "messages.apple", 5, nil), "5 apples")
}

func TestChoiceUsesTheLanguagesPluralForms(t *testing.T) {
	t.Parallel()

	english := newApp(t)
	expect(t, lang.Choice(english.Context(), "messages.files", 1, nil), "one file")
	expect(t, lang.Choice(english.Context(), "messages.files", 2, nil), "many files")

	russian := newApp(t, laraveltest.Env(map[string]string{"APP_LOCALE": "ru"}))
	expect(t, lang.Choice(russian.Context(), "messages.files", 1, nil), "файл")
	expect(t, lang.Choice(russian.Context(), "messages.files", 2, nil), "файла")
	expect(t, lang.Choice(russian.Context(), "messages.files", 5, nil), "файлов")
	expect(t, lang.Choice(russian.Context(), "messages.files", 21, nil), "файл")

	chinese := newApp(t, laraveltest.Env(map[string]string{"APP_LOCALE": "zh"}))
	expect(t, lang.Choice(chinese.Context(), "messages.files", 1, nil), "个文件")
	expect(t, lang.Choice(chinese.Context(), "messages.files", 5, nil), "个文件")
}

func TestChoiceUsesTheFallbackLanguagesPluralRule(t *testing.T) {
	t.Parallel()

	client := newApp(t, laraveltest.Env(map[string]string{"APP_LOCALE": "lv"}))
	ctx := client.Context()

	expect(t, lang.Choice(ctx, "messages.files", 1, nil), "one file")
	expect(t, lang.Choice(ctx, "messages.files", 2, nil), "many files")
}

func TestChoiceReplacesCountLast(t *testing.T) {
	t.Parallel()

	client := newApp(t)

	expect(t, lang.Choice(client.Context(), "messages.apple", 1234, map[string]string{"count": "1,234"}), "1,234 apples")
}

func TestGetReadsPackageNamespaces(t *testing.T) {
	t.Parallel()

	client := billingApp(t)

	expect(t, lang.Get(client.Context(), "billing::messages.paid", map[string]string{"number": "123"}), "Invoice 123 paid")
	expect(t, lang.Get(client.Context(), "billing::messages.unknown", nil), "billing::messages.unknown")
}

func TestPathDefaultsToTheApplicationLangDirectory(t *testing.T) {
	t.Parallel()

	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{lang.New()},
	}, laraveltest.Env(map[string]string{"APP_BASE_PATH": "lang/testdata/app"}))

	expect(t, lang.Get(client.Context(), "Default path", nil), "Found")
}
