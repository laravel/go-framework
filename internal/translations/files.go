package translations

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"go.laravel.com/internal/plural"
)

// Files are the translations read from one directory of JSON files.
type Files struct {
	files []file
}

type file struct {
	locale string
	lines  map[string]line
}

// Read reads the JSON files at the root of fsys, and fails when there are
// none, since a directory embedded with its parent hides them.
func Read(fsys fs.FS) (*Files, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("the translations can't be read: %w", err)
	}

	files := &Files{}
	for _, entry := range entries {
		locale, ok := LocaleOf(entry.Name())
		if !ok || entry.IsDir() {
			continue
		}
		data, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("the translations can't be read: %w", err)
		}
		lines, err := parseFile(data)
		if err != nil {
			return nil, fmt.Errorf("the translations in %s aren't valid: %w", entry.Name(), err)
		}
		files.files = append(files.files, file{locale: locale, lines: lines})
	}
	if len(files.files) == 0 {
		return nil, errors.New(`the translations have no JSON files, such as es.json, at the root of their fs.FS: embed them from their own directory, or pass it with fs.Sub(files, "lang")`)
	}

	return files, nil
}

// LocaleOf returns the language that a file translates into, such as es for
// es.json, and whether the file is one of translations.
func LocaleOf(name string) (string, bool) {
	locale, ok := strings.CutSuffix(name, ".json")

	return locale, ok && locale != "" && locale[0] != '.'
}

func parseFile(data []byte) (map[string]line, error) {
	var entries map[string]jsontext.Value
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}

	lines := make(map[string]line, len(entries))
	for text, value := range entries {
		parsed, err := parseLine(value)
		if err != nil {
			return nil, fmt.Errorf("the translation of %q %w", text, err)
		}
		// An empty translation isn't written yet, so it counts as missing.
		if parsed.text != "" {
			lines[text] = parsed
		}
	}

	return lines, nil
}

// A line is a text's translation into one language.
type line struct {
	// text is the translation, or its other form when it has several.
	text string
	// forms are the forms besides other, by plural category or by exact
	// number, such as =0.
	forms map[string]string
}

func parseLine(value jsontext.Value) (line, error) {
	switch value.Kind() {
	case '"':
		var text string
		err := json.Unmarshal(value, &text)

		return line{text: text}, err
	case '{':
	default:
		return line{}, errors.New("must be a string or an object of plural forms")
	}

	var entries map[string]jsontext.Value
	if err := json.Unmarshal(value, &entries); err != nil {
		return line{}, err
	}
	if _, ok := entries["other"]; !ok {
		return line{}, errors.New("has plural forms but no form named other, which the rest fall back to")
	}

	parsed := line{forms: map[string]string{}}
	for form, value := range entries {
		if !slices.Contains(plural.Categories, form) && !exactForm.MatchString(form) {
			return line{}, fmt.Errorf("has the unknown plural form %q: use zero, one, two, few, many, other, or a number such as =0", form)
		}
		var text string
		if value.Kind() != '"' {
			return line{}, fmt.Errorf("has a plural form %q that isn't a string", form)
		}
		if err := json.Unmarshal(value, &text); err != nil {
			return line{}, err
		}
		switch {
		case form == "other":
			parsed.text = text
		case text != "":
			parsed.forms[form] = text
		}
	}

	return parsed, nil
}

var exactForm = regexp.MustCompile(`^=-?\d+(?:\.\d+)?$`)

// forCount returns the form for that exact count, or else for its category in
// locale, or else other.
func (l line) forCount(count, locale string) string {
	if len(l.forms) == 0 {
		return l.text
	}
	if text, ok := l.forms["="+count]; ok {
		return text
	}
	if text, ok := l.forms[plural.Category(count, locale)]; ok {
		return text
	}

	return l.text
}
