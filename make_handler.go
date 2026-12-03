package laravel

import (
	"context"
	"errors"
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

// handlersDir is where make:handler writes handlers, relative to the
// application's base path.
const handlersDir = "handlers"

type makeHandlerCommand struct{ app *App }

func (*makeHandlerCommand) Name() string        { return "make:handler" }
func (*makeHandlerCommand) Description() string { return "Create a resource handler" }

func (*makeHandlerCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The handler's package, such as posts, or billing/invoices",
		Required:    true,
	}}
}

func (m *makeHandlerCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeHandler(c, c.Args[0])
}

// makeHandler writes a resource's handlers to handlers/NAME/NAME.go. The
// functions are the actions [routing.Resource] registers.
func (a *App) makeHandler(c *console.Console, name string) error {
	rel, pkg, file, err := parseHandlerName(name)
	if err != nil {
		return err
	}

	dir := filepath.Join(a.Config().App.BasePath, handlersDir, rel)
	display := filepath.ToSlash(filepath.Join(handlersDir, rel, file))
	if fileExists(dir) {
		pkg = packageName(dir)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file), handlerStub(pkg))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a handler already exists in `%s`", display)
	}
	if err != nil {
		return err
	}

	c.Success("Handler created at `" + display + "`.")
	c.Info(fmt.Sprintf("Register it with `route.Resource(%q, routing.Resource{Index: %s.Index})` in `routes/web.go`.", filepath.ToSlash(rel), pkg))

	return nil
}

func fileExists(dir string) bool {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, match := range matches {
		if !strings.HasSuffix(match, "_test.go") {
			return true
		}
	}

	return false
}

// parseHandlerName reads make:handler's NAME as the directory under
// handlers, the package's own name, and the file's name.
func parseHandlerName(name string) (dir, pkg, file string, err error) {
	name = strings.Trim(strings.TrimSpace(name), "/")
	if name == "" || strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '/'
	}) {
		return "", "", "", fmt.Errorf("handler name `%s` needs a lowercase path, such as `posts`", name)
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		part = str.Snake(part)
		if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(part) || token.IsKeyword(part) {
			return "", "", "", fmt.Errorf("handler name `%s` needs a lowercase path, such as `posts`", name)
		}
		if strings.HasSuffix(part, "_test") {
			return "", "", "", fmt.Errorf("handler name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
		}
		parts[i] = part
	}
	pkg = parts[len(parts)-1]

	return filepath.Join(parts...), pkg, pkg + ".go", nil
}

// handlerStub returns a resource handler's source. Each function is one
// action of routing.Resource.
func handlerStub(pkg string) []byte {
	actions := []string{"Index", "Create", "Store", "Show", "Edit", "Update", "Destroy"}
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport \"go.laravel.com/web\"\n", pkg)
	for _, action := range actions {
		fmt.Fprintf(&b, "\nfunc %s(r *web.Request) *web.Response {\n\treturn web.JSON(nil)\n}\n", action)
	}

	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		panic("laravel: the handler stub doesn't parse: " + err.Error())
	}

	return formatted
}
