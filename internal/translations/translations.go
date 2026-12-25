// Package translations holds an application's translations, which package
// lang is the public face of, and translates the framework's own text.
//
// Each language has a JSON file, such as es.json, that maps English text to
// its translation. A context carries the language that its work is in, and
// without one the work is in the application's.
package translations

import (
	"context"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"go.laravel.com/internal/reload"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/values"
	bcp47 "golang.org/x/text/language"
)

// Options are the settings and files of a [Set].
type Options struct {
	// Locale is the application's language, and Fallback the one whose
	// translations stand in for another language's missing ones.
	Locale, Fallback string
	// Packages are the translations of the application's packages. A later
	// package's translation of a text replaces an earlier one's.
	Packages []*Files
	// App holds the application's files, whose translations replace the
	// packages'. Nil means it has none.
	App fs.FS
	// Reload reads App again when its files change, for development.
	Reload bool
	// Logger warns of a changed file that isn't valid. Nil means
	// slog.Default.
	Logger *slog.Logger
}

// A Set is an application's translations into every language.
type Set struct {
	options Options
	mu      sync.Mutex
	current atomic.Pointer[catalog]
}

// catalog is the translations as one reading of the files left them.
type catalog struct {
	// languages holds each language's translations by its normalized name.
	languages map[string]*language
	stamp     string
}

type language struct {
	// name is the language as its file spells it, such as pt_BR.
	name string
	// app reports whether the application has a file for the language, rather
	// than only its packages.
	app   bool
	lines map[string]line
}

// New reads the application's files, and fails on one that isn't valid.
func New(options Options) (*Set, error) {
	s := &Set{options: options}
	stamp := s.stamp()
	c, err := s.read()
	if err != nil {
		return nil, err
	}
	c.stamp = stamp
	s.current.Store(c)

	return s, nil
}

// HasApp reports whether the application registered files of its own.
func (s *Set) HasApp() bool {
	return s.options.App != nil
}

func (s *Set) read() (*catalog, error) {
	c := &catalog{languages: map[string]*language{}}
	for _, files := range s.options.Packages {
		c.add(files, false)
	}
	if s.options.App != nil {
		files, err := Read(s.options.App)
		if err != nil {
			return nil, err
		}
		c.add(files, true)
	}

	return c, nil
}

func (c *catalog) add(files *Files, app bool) {
	for _, file := range files.files {
		name := Normalize(file.locale)
		l, ok := c.languages[name]
		if !ok {
			l = &language{lines: map[string]line{}}
			c.languages[name] = l
		}
		l.name = file.locale
		l.app = l.app || app
		maps.Copy(l.lines, file.lines)
	}
}

// load returns the translations, reading the application's again first when
// its files have changed during development. A changed file that isn't valid
// leaves the translations as they were.
func (s *Set) load() *catalog {
	c := s.current.Load()
	if !s.options.Reload || c.stamp == s.stamp() {
		return c
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	stamp := s.stamp()
	if c = s.current.Load(); c.stamp == stamp {
		return c
	}
	changed, err := s.read()
	if err != nil {
		logger := s.options.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("translations not reloaded", "error", err)
		changed = &catalog{languages: c.languages}
	}
	changed.stamp = stamp
	s.current.Store(changed)

	return changed
}

func (s *Set) stamp() string {
	if !s.options.Reload {
		return ""
	}

	return reload.Fingerprint(s.options.App)
}

// find looks for a translation in locale, then in the locales it belongs to,
// and then the same for the fallback locale. It returns the translation with
// the name of the language it's from, whose plural rules it follows.
func (s *Set) find(locale, text string) (line, string, bool) {
	c := s.load()
	if len(c.languages) == 0 {
		return line{}, "", false
	}
	for _, locale := range [2]string{locale, s.options.Fallback} {
		for name := range lineage(locale) {
			if l, ok := c.languages[name]; ok {
				if found, ok := l.lines[text]; ok {
					return found, l.name, true
				}
			}
		}
	}

	return line{}, "", false
}

// Prefer returns the application's language that best matches preferred,
// language tags with the most preferred first, or the default language when
// none does. Languages that only a package has don't count.
func (s *Set) Prefer(preferred []string) string {
	type candidate struct {
		locale  string
		lineage []string
	}
	locales := []candidate{{s.options.Locale, slices.Collect(lineage(s.options.Locale))}}
	c := s.load()
	for _, name := range slices.Sorted(maps.Keys(c.languages)) {
		if l := c.languages[name]; l.app {
			locales = append(locales, candidate{l.name, slices.Collect(lineage(name))})
		}
	}

	for _, tag := range preferred {
		if tag == "*" {
			return s.options.Locale
		}
		names := slices.Collect(lineage(tag))
		for _, name := range names {
			for _, l := range locales {
				if slices.Index(l.lineage, name) == 0 {
					return l.locale
				}
			}
		}
		// A visitor who reads pt can read the application's pt_BR.
		for _, name := range names {
			for _, l := range locales {
				if slices.Contains(l.lineage, name) {
					return l.locale
				}
			}
		}
	}

	return s.options.Locale
}

// Normalize returns the spelling that locales are compared by, so pt-br
// matches pt_BR.
func Normalize(locale string) string {
	return strings.ToLower(strings.ReplaceAll(locale, "-", "_"))
}

// lineage yields the normalized locale, and then each broader one whose
// readers share its script: pt_br and pt, but zh_tw and zh_hant, since zh is
// Simplified Chinese.
func lineage(locale string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for name := Normalize(locale); name != "" && yield(name); {
			name = parent(name)
		}
	}
}

// parent returns the parent that Unicode gives a normalized locale, or "" when
// it has none.
func parent(locale string) string {
	first, _, found := strings.Cut(locale, "_")
	if !found {
		return ""
	}
	// Parsing takes quadratic time, and a visitor may send a tag of any length.
	if len(locale) > 100 {
		return first
	}
	tag, err := bcp47.Raw.Parse(locale)
	if err != nil {
		return first
	}

	// Unicode leaves out a language's usual script, but zh_hans_cn belongs to
	// zh_hans too.
	if base, script, region := tag.Raw(); script != (bcp47.Script{}) && region != (bcp47.Region{}) {
		return Normalize(base.String() + "_" + script.String())
	}
	if broader := tag.Parent(); !broader.IsRoot() {
		return Normalize(broader.String())
	}

	return ""
}

// From returns the translations of the application that ctx carries, or nil
// when ctx carries none.
func From(ctx context.Context) *Set {
	app, ok := scope.Find[interface{ Translations() *Set }](ctx)
	if !ok {
		return nil
	}

	return app.Translations()
}

// Locale returns the language that ctx's work is in: the one it carries, or
// else the application's.
func (s *Set) Locale(ctx context.Context) string {
	if locale := values.Locale(ctx); locale != "" {
		return locale
	}

	return s.options.Locale
}

// WithLocale returns a copy of ctx whose work is in locale, or ctx itself for
// an empty locale.
func WithLocale(ctx context.Context, locale string) context.Context {
	if locale == "" {
		return ctx
	}

	return values.WithLocale(ctx, locale)
}

// Text translates text into ctx's language without filling in its
// placeholders. Without a translation, or outside an application, it returns
// text as written.
func Text(ctx context.Context, text string) string {
	if s := From(ctx); s != nil {
		if found, _, ok := s.find(s.Locale(ctx), text); ok {
			return found.text
		}
	}

	return text
}

// Get translates text and fills in its placeholders from pairs of names and
// values. It fails when pairs aren't pairs.
func Get(ctx context.Context, text string, pairs ...any) (string, error) {
	if err := checkPairs(pairs); err != nil {
		return "", err
	}

	return replace(Text(ctx, text), pairs), nil
}

// Choice translates plural into the form that count needs, and fills in
// :count and its placeholders from pairs. Without a translation, the text is
// singular or plural as written. It fails when count isn't a number, or pairs
// aren't pairs.
func Choice(ctx context.Context, count any, singular, plural string, pairs ...any) (string, error) {
	if err := checkPairs(pairs); err != nil {
		return "", err
	}
	number, err := formatCount(count)
	if err != nil {
		return "", err
	}

	text := plural
	if number == "1" {
		text = singular
	}
	if s := From(ctx); s != nil {
		if found, locale, ok := s.find(s.Locale(ctx), plural); ok {
			text = found.forCount(number, locale)
		}
	}

	// The caller's pairs come first, so a count among them can format the
	// number.
	return replace(text, append(slices.Clip(pairs), "count", number)), nil
}
