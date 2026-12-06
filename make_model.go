package laravel

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"go.laravel.com/console"
	"go.laravel.com/str"
)

// modelsDir is where make:model writes models, relative to the application's
// base path.
const modelsDir = "models"

type makeModelCommand struct {
	app *App

	migration bool
}

func (*makeModelCommand) Name() string        { return "make:model" }
func (*makeModelCommand) Description() string { return "Create a model" }

func (*makeModelCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The model's type, such as Post, or orders.Invoice for a model in the orders package",
		Required:    true,
	}}
}

func (m *makeModelCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&m.migration, "migration", false, "Also create the model's table migration")
}

func (m *makeModelCommand) Run(_ context.Context, c *console.Console) error {
	migration := m.migration
	m.migration = false

	return m.app.makeModel(c, c.Args[0], migration)
}

// makeModel writes a model to the models directory, or to the package that
// name starts with, as in orders.Invoice. With migration, it also writes the
// table's create migration.
func (a *App) makeModel(c *console.Console, name string, migration bool) error {
	pkgDir, typeName, file, table, err := parseModelName(name)
	if err != nil {
		return err
	}

	base := a.Config().App.BasePath
	dir := filepath.Join(base, pkgDir)
	display := filepath.ToSlash(filepath.Join(pkgDir, file+".go"))
	pkg := modelsDir
	if pkgDir != modelsDir {
		pkg = packageName(dir)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file+".go"), modelStub(pkg, typeName))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a model already exists in `%s`", display)
	}
	if err != nil {
		return err
	}

	c.Success("Model created at `" + display + "`.")
	if !migration {
		return nil
	}

	return a.makeMigration(c, "create_"+table+"_table", table, "")
}

// parseModelName reads make:model's NAME as the model's package directory,
// its type, its file's name without .go, and its table.
func parseModelName(name string) (pkgDir, typeName, file, table string, err error) {
	pkgDir, typeName = modelsDir, strings.TrimSpace(name)
	if strings.ContainsFunc(typeName, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.' && r != '/'
	}) {
		return "", "", "", "", fmt.Errorf("model name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	if before, after, ok := strings.Cut(typeName, "."); ok {
		pkgDir, typeName = before, after
		if !regexp.MustCompile(`^[a-z][a-z0-9_]*(/[a-z][a-z0-9_]*)*$`).MatchString(pkgDir) || token.IsKeyword(filepath.Base(pkgDir)) {
			return "", "", "", "", fmt.Errorf("package `%s` needs a lowercase path, such as `orders`", before)
		}
	}
	typeName = str.Studly(typeName)
	if !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(typeName) || token.IsKeyword(typeName) || token.IsKeyword(strings.ToLower(typeName)) {
		return "", "", "", "", fmt.Errorf("model name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	file = str.Snake(typeName)
	if strings.HasSuffix(file, "_test") {
		return "", "", "", "", fmt.Errorf("model name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	return pkgDir, typeName, file, str.Snake(str.Plural(typeName)), nil
}

// modelStub returns a new model's source.
func modelStub(pkg, typeName string) []byte {
	source := fmt.Sprintf(`package %s

import "time"

type %[2]s struct {
	ID        int64     `+"`json:\"id\"`"+`
	CreatedAt time.Time `+"`json:\"created_at\"`"+`
	UpdatedAt time.Time `+"`json:\"updated_at\"`"+`
}
`, pkg, typeName)

	formatted, err := format.Source([]byte(source))
	if err != nil {
		panic("laravel: the model stub doesn't parse: " + err.Error())
	}

	return formatted
}
