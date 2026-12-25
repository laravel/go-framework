package laravel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/internal/messages"
	"go.laravel.com/internal/plural"
	"go.laravel.com/internal/translations"
)

// langDir is where the application's translations are, relative to its base
// path.
const langDir = "lang"

// langFile is a new lang.go, which embeds the translations.
const langFile = `package lang

import "embed"

//go:embed *.json
var Files embed.FS
`

type langPublishCommand struct{ app *App }

func (*langPublishCommand) Name() string        { return "lang:publish" }
func (*langPublishCommand) Description() string { return "Add Laravel's messages to a language file" }

func (*langPublishCommand) Arguments() []Argument {
	return []Argument{{Name: "LOCALE", Description: "The language to translate into, such as es or pt_BR", Required: true}}
}

// Run adds each message that Laravel translates to the language's file with an
// empty translation, leaving the translations that are already there.
func (l *langPublishCommand) Run(_ context.Context, c *console.Console) error {
	locale := c.Args[0]
	forms, ok := plural.Forms(locale)
	if !ok {
		return fmt.Errorf("`%s` isn't a language code, such as `es` or `pt_BR`", locale)
	}

	dir := filepath.Join(l.app.Config().App.BasePath, langDir)
	name, embedded, err := findLanguage(dir, locale)
	if err != nil {
		return err
	}
	path, display := filepath.Join(dir, name), "`"+langDir+"/"+name+"`"
	lines := map[string]jsontext.Value{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &lines); err != nil {
			return fmt.Errorf("%s isn't valid: %w", display, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	before := len(lines)
	addMessages(lines, forms)
	data, err := encodeLanguage(lines)
	if err != nil {
		return fmt.Errorf("%s isn't valid: %w", display, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	if !embedded {
		if err := createFile(filepath.Join(dir, "lang.go"), []byte(langFile)); err != nil {
			return err
		}
	}

	switch added := len(lines) - before; added {
	case 0:
		c.Info("No messages to add to " + display + ".")
	case 1:
		c.Success("1 message added to " + display + ".")
	default:
		c.Success(strconv.Itoa(added) + " messages added to " + display + ".")
	}
	if !l.app.translations.HasApp() {
		c.Info("Register your translations with `Translations: lang.Files` in `bootstrap/app.go`.")
	}

	return nil
}

// findLanguage returns the name of the locale's file as dir already spells it,
// such as pt_BR.json for pt-br, and whether dir has a Go file to embed it.
func findLanguage(dir, locale string) (name string, embedded bool, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false, err
	}

	name = locale + ".json"
	for _, entry := range entries {
		if existing, ok := translations.LocaleOf(entry.Name()); ok && translations.Normalize(existing) == translations.Normalize(locale) {
			name = entry.Name()
		}
		if strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			embedded = true
		}
	}

	return name, embedded, nil
}

// addMessages adds the messages that lines lacks, with an empty translation,
// or one for each of forms when the message has a plural.
func addMessages(lines map[string]jsontext.Value, forms []string) {
	for _, text := range slices.Concat(slices.Collect(maps.Values(messages.Validation)), messages.Texts) {
		if _, ok := lines[text]; !ok {
			lines[text] = jsontext.Value(`""`)
		}
	}

	empty := make(map[string]string, len(forms))
	for _, form := range forms {
		empty[form] = ""
	}
	for _, text := range messages.Plurals {
		if _, ok := lines[text]; !ok {
			lines[text], _ = json.Marshal(empty)
		}
	}
}

// encodeLanguage returns lines as a JSON file in alphabetical order, with each
// text's plural forms in the order that people count in.
func encodeLanguage(lines map[string]jsontext.Value) ([]byte, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.WithIndent("    "))
	texts := slices.SortedFunc(maps.Keys(lines), func(a, b string) int {
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})

	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return nil, err
	}
	for _, text := range texts {
		if err := enc.WriteToken(jsontext.String(text)); err != nil {
			return nil, err
		}
		value := lines[text]
		if value.Kind() == '{' {
			var forms map[string]jsontext.Value
			if err := json.Unmarshal(value, &forms); err != nil {
				return nil, err
			}
			if err := writeForms(enc, forms); err != nil {
				return nil, err
			}
			continue
		}
		if err := enc.WriteValue(value); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return nil, err
	}

	return append(bytes.TrimSpace(buf.Bytes()), '\n'), nil
}

// writeForms writes a text's plural forms: exact numbers such as =0 first, and
// then the categories from zero to other.
func writeForms(enc *jsontext.Encoder, forms map[string]jsontext.Value) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, form := range slices.SortedFunc(maps.Keys(forms), compareForms) {
		if err := enc.WriteToken(jsontext.String(form)); err != nil {
			return err
		}
		if err := enc.WriteValue(forms[form]); err != nil {
			return err
		}
	}

	return enc.WriteToken(jsontext.EndObject)
}

func compareForms(a, b string) int {
	exact := func(form string) float64 {
		number, _ := strconv.ParseFloat(strings.TrimPrefix(form, "="), 64)
		return number
	}

	return cmp.Or(
		cmp.Compare(slices.Index(plural.Categories, a), slices.Index(plural.Categories, b)),
		cmp.Compare(exact(a), exact(b)),
	)
}
