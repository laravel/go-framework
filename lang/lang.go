// Package lang translates messages the way Laravel does, reading the same
// lang/{locale}.json and lang/{locale}/{group}.json files that a PHP or Rust
// Laravel application uses.
//
// Install the translator as a package and call [Get] or [Choice] from a
// handler, job, or command:
//
//	laravel.Options{
//		Packages: []laravel.Package{lang.New()},
//	}
//
//	lang.Get(r.Context(), "messages.welcome", map[string]string{"name": "Taylor"})
//	lang.Choice(r.Context(), "messages.apples", 3, nil)
//
// The translator reads lang files beneath the application's base path, so an
// application whose APP_BASE_PATH is the project root finds them in
// lang/{locale}.json beside bootstrap and routes. Set [Config.Path] to load
// them from somewhere else.
package lang

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/internal/scope"
)

// Config holds the translator's settings.
type Config struct {
	// Locale is the language the application translates into by default,
	// read from APP_LOCALE and defaulting to en. A request may override it
	// with [WithLocale].
	Locale string
	// Fallback is the language the translator checks when a key is missing
	// from Locale, read from APP_FALLBACK_LOCALE and defaulting to en.
	Fallback string
	// Path is the directory that holds the lang files, defaulting to the
	// lang directory beneath the application's base path.
	Path string
}

// Source is how a package contributes its own translations. A package
// registers a value implementing Source with [laravel.Registrar.Services],
// and the translator then resolves keys of the form namespace::group.key from
// the returned files, like Laravel's loadTranslationsFrom:
//
//	func (p *Billing) Translations() map[string]fs.FS {
//		return map[string]fs.FS{"billing": p.lang}
//	}
//
// Each file system has the same layout as the application's lang directory:
// {locale}.json and {locale}/{group}.json.
type Source interface {
	// Translations maps a namespace to the files that hold its lang files.
	Translations() map[string]fs.FS
}

// Translator translates messages for one application. Build one with [New]
// and install it with laravel.Options.Packages, or call [Get] and [Choice],
// which find the installed translator in the context.
type Translator struct {
	configure []func(*Config)

	locale   string
	fallback string
	path     string

	mu         sync.Mutex
	sources    bool
	base       *catalog
	namespaces map[string]*catalog
}

// New returns a translator package. Each configure function changes the
// settings the translator read from the environment before it loads them.
func New(configure ...func(*Config)) *Translator {
	return &Translator{configure: configure}
}

// Register installs the translator in an application. It reads APP_LOCALE and
// APP_FALLBACK_LOCALE, loads the application's lang files, and registers the
// translator as a service so [Get] and [Choice] can find it.
func (t *Translator) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Locale:   env.String("APP_LOCALE", "en"),
		Fallback: env.String("APP_FALLBACK_LOCALE", "en"),
	}
	for _, change := range t.configure {
		change(&cfg)
	}

	t.locale = cmp.Or(cfg.Locale, "en")
	t.fallback = cmp.Or(cfg.Fallback, "en")
	t.path = cfg.Path
	if t.path == "" {
		t.path = filepath.Join(app.Config().App.BasePath, "lang")
	}

	base, err := loadCatalog(os.DirFS(t.path))
	if err != nil {
		return fmt.Errorf("lang: %s: %w", t.path, err)
	}

	t.mu.Lock()
	t.base = base
	if t.namespaces == nil {
		t.namespaces = map[string]*catalog{}
	}
	t.sources = false
	t.mu.Unlock()

	app.Services(t)

	return nil
}

// Get returns the translation of key in the request's language, applying
// replace to :key, :Key, and :KEY placeholders. It checks the fallback
// language before returning key itself.
func Get(ctx context.Context, key string, replace map[string]string) string {
	return From(ctx).Get(ctx, key, replace)
}

// Choice returns the plural form of key for count in the request's language,
// with :count set to count unless replace sets it. The plural rule is that of
// the language the line came from, so a fallback line follows the fallback
// language's rule.
func Choice(ctx context.Context, key string, count int, replace map[string]string) string {
	return From(ctx).Choice(ctx, key, count, replace)
}

// Locale returns the language the request translates into: the one set with
// [WithLocale], or the application's configured locale.
func Locale(ctx context.Context) string {
	return From(ctx).localeFor(ctx)
}

// WithLocale returns ctx translating into locale, such as a middleware that
// picks a language for one request. It does not persist anything, so session
// and user preferences stay in the application.
func WithLocale(ctx context.Context, locale string) context.Context {
	return context.WithValue(ctx, localeKey{}, locale)
}

// From returns the translator installed on ctx's application. It panics when
// the application did not list [New] in its packages.
func From(ctx context.Context) *Translator {
	return laravel.ServicesOf[*Translator](ctx)
}

type localeKey struct{}

// Get returns the translation of key, as [Get] does for the package function.
func (t *Translator) Get(ctx context.Context, key string, replace map[string]string) string {
	t.loadSources(ctx)

	line, _, ok := t.lookup(t.localeFor(ctx), key)
	if !ok {
		line = key
	}

	return replacePlaceholders(line, replace)
}

// Choice returns the plural form of key for count, as [Choice] does for the
// package function.
func (t *Translator) Choice(ctx context.Context, key string, count int, replace map[string]string) string {
	t.loadSources(ctx)

	locale := t.localeFor(ctx)
	line, at, ok := t.lookup(locale, key)
	if !ok {
		line, at = key, locale
	}

	replace = maps.Clone(replace)
	if replace == nil {
		replace = map[string]string{}
	}
	if _, set := replace["count"]; !set {
		replace["count"] = strconv.Itoa(count)
	}

	return replacePlaceholders(choose(line, float64(count), at), replace)
}

// localeFor returns the language ctx translates into.
func (t *Translator) localeFor(ctx context.Context) string {
	if locale, ok := ctx.Value(localeKey{}).(string); ok && locale != "" {
		return locale
	}

	return cmp.Or(t.locale, "en")
}

// loadSources loads the translations of every package that implements
// [Source] once, so a request does not scan the application's services on
// every lookup.
func (t *Translator) loadSources(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.sources {
		return
	}

	for _, service := range scope.Get[interface{ Services() []any }](ctx, "lang.From").Services() {
		source, ok := service.(Source)
		if !ok {
			continue
		}
		for namespace, files := range source.Translations() {
			if namespace == "" {
				continue
			}
			catalog, err := loadCatalog(files)
			if err != nil {
				panic(fmt.Sprintf("lang: translations for %q: %v", namespace, err))
			}
			t.namespaces[namespace] = catalog
		}
	}

	t.sources = true
}

// lookup finds key in locale then the fallback language, returning the line and
// the language it came from.
func (t *Translator) lookup(locale, key string) (line, at string, ok bool) {
	namespace, rest := splitNamespace(key)

	for _, candidate := range t.locales(locale) {
		catalog := t.base
		if namespace != "" {
			catalog = t.namespaces[namespace]
		}
		if value, found := catalog.find(candidate, rest); found {
			return value, candidate, true
		}
	}

	return "", locale, false
}

// locales returns the language to check first and the fallback language when
// it differs.
func (t *Translator) locales(locale string) []string {
	locale = cmp.Or(locale, t.locale, "en")
	if t.fallback != "" && t.fallback != locale {
		return []string{locale, t.fallback}
	}

	return []string{locale}
}

// splitNamespace separates a namespaced key such as billing::messages.paid into
// its namespace and the key within it.
func splitNamespace(key string) (namespace, rest string) {
	if namespace, rest, ok := strings.Cut(key, "::"); ok {
		return namespace, rest
	}

	return "", key
}

// catalog holds the lines of every locale, split into the JSON translations and
// the group files.
type catalog struct {
	// json maps a locale to the keys of its {locale}.json.
	json map[string]map[string]string
	// lines maps a locale to the keys of every {locale}/{group}.json, flattened.
	lines map[string]map[string]string
}

// find returns the line for key in locale, checking the JSON translations
// before the group files.
func (c *catalog) find(locale, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	if line, ok := c.json[locale][key]; ok {
		return line, true
	}
	if line, ok := c.lines[locale][key]; ok {
		return line, true
	}

	return "", false
}

// loadCatalog reads the lang files in files: {locale}.json at the top level and
// {locale}/{group}.json in each locale directory. A missing directory is an
// empty catalog.
func loadCatalog(files fs.FS) (*catalog, error) {
	c := &catalog{
		json:  map[string]map[string]string{},
		lines: map[string]map[string]string{},
	}

	entries, err := fs.ReadDir(files, ".")
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		name := entry.Name()

		if entry.IsDir() {
			if err := c.loadGroup(files, name); err != nil {
				return nil, err
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}

		locale := strings.TrimSuffix(name, ".json")
		lines, err := readLines(files, name)
		if err != nil {
			return nil, err
		}
		merge(c.json, locale, lines)
	}

	return c, nil
}

// loadGroup reads the {group}.json files in the locale directory locale.
func (c *catalog) loadGroup(files fs.FS, locale string) error {
	entries, err := fs.ReadDir(files, locale)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}

		group := strings.TrimSuffix(name, ".json")
		lines, err := readLines(files, path.Join(locale, name))
		if err != nil {
			return err
		}

		into := c.lines[locale]
		if into == nil {
			into = map[string]string{}
			c.lines[locale] = into
		}
		for key, line := range lines {
			into[key] = line
			// A group file may key its lines by the item alone, like a PHP
			// Laravel array file, or by the full dotted key.
			if !strings.HasPrefix(key, group+".") {
				into[group+"."+key] = line
			}
		}
	}

	return nil
}

// readLines reads one JSON file whose values are strings.
func readLines(files fs.FS, name string) (map[string]string, error) {
	data, err := fs.ReadFile(files, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	lines := map[string]string{}
	if err := json.Unmarshal(data, &lines); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	return lines, nil
}

// merge adds lines to the locale's map.
func merge(into map[string]map[string]string, locale string, lines map[string]string) {
	if len(lines) == 0 {
		return
	}

	m := into[locale]
	if m == nil {
		m = map[string]string{}
		into[locale] = m
	}
	maps.Copy(m, lines)
}

// replacePlaceholders fills :name, :Name, and :NAME from replace. Longer keys
// replace first, and replacements are atomic, so a value containing another
// key's text is left alone.
func replacePlaceholders(line string, replace map[string]string) string {
	if len(replace) == 0 {
		return line
	}

	type substitution struct{ old, new string }
	subs := make([]substitution, 0, len(replace)*3)
	seen := map[string]int{}

	add := func(old, new string) {
		if at, ok := seen[old]; ok {
			subs[at].new = new
			return
		}
		seen[old] = len(subs)
		subs = append(subs, substitution{old, new})
	}

	for key, value := range replace {
		add(":"+upperFirst(key), upperFirst(value))
	}
	for key, value := range replace {
		add(":"+strings.ToUpper(key), strings.ToUpper(value))
	}
	for key, value := range replace {
		add(":"+key, value)
	}

	// strings.Replacer matches at each position in the order given, so sort the
	// longer placeholders first: :foobar replaces before :foo.
	slices.SortStableFunc(subs, func(a, b substitution) int {
		return cmp.Compare(len(b.old), len(a.old))
	})

	args := make([]string, 0, len(subs)*2)
	for _, sub := range subs {
		args = append(args, sub.old, sub.new)
	}

	return strings.NewReplacer(args...).Replace(line)
}

// upperFirst uppercases the first rune of s.
func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}

	return string(unicode.ToUpper(r)) + s[size:]
}
