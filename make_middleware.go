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

	"go.laravel.com/console"
	"go.laravel.com/str"
)

// middlewareDir is where make:middleware writes middleware, relative to the
// application's base path.
const middlewareDir = "middleware"

type makeMiddlewareCommand struct{ app *App }

func (*makeMiddlewareCommand) Name() string        { return "make:middleware" }
func (*makeMiddlewareCommand) Description() string { return "Create a middleware" }

func (*makeMiddlewareCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The middleware's type, such as EnsureAdmin or LogRequests",
		Required:    true,
	}}
}

func (m *makeMiddlewareCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeMiddleware(c, c.Args[0])
}

// makeMiddleware writes a middleware to the middleware directory and adds it
// to the All list in middleware/middleware.go.
func (a *App) makeMiddleware(c *console.Console, name string) error {
	typeName, file, err := parseMiddlewareName(name)
	if err != nil {
		return err
	}

	dir := filepath.Join(a.Config().App.BasePath, middlewareDir)
	display := func(file string) string { return filepath.ToSlash(filepath.Join(middlewareDir, file)) }

	list, err := addToAll(filepath.Join(dir, "middleware.go"), display("middleware.go"), typeName+"{},", middlewareFile)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file+".go"), middlewareStub(list.pkg, typeName))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a middleware already exists in `%s`", display(file+".go"))
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(list.path, list.contents, 0o644); err != nil {
		return err
	}

	c.Success("Middleware created at `" + display(file+".go") + "`.")
	if list.created {
		c.Info("Register your middleware with `Middleware: middleware.All` in your route groups.")
	}

	return nil
}

// parseMiddlewareName reads make:middleware's NAME as the middleware's type
// name and its file name without .go.
func parseMiddlewareName(name string) (typeName, file string, err error) {
	typeName = strings.TrimSpace(name)
	typeName = str.UpperFirst(typeName)
	if strings.ContainsAny(typeName, "-_ ") {
		typeName = str.Studly(typeName)
	}
	if !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(typeName) || token.IsKeyword(typeName) {
		return "", "", fmt.Errorf("middleware name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	file = str.Snake(typeName)
	if strings.HasSuffix(file, "_test") {
		return "", "", fmt.Errorf("middleware name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	return typeName, file, nil
}

// middlewareFile is a new middleware.go, with %s for its first entry.
const middlewareFile = `// Package middleware holds the application's HTTP middleware.
package middleware

import "go.laravel.com/web"

// All are the application's middleware.
var All = []web.Middleware{
	%s
}
`

// middlewareStub returns a new middleware's source.
func middlewareStub(pkg, typeName string) []byte {
	source := fmt.Sprintf(`package %s

import "go.laravel.com/web"

// %[2]s is a middleware that handles incoming requests.
type %[2]s struct {
	// Add configuration fields here if needed
}

// Handle processes the request and passes it to the next handler.
func (m %[2]s) Handle(r *web.Request, next web.Next) *web.Response {
	// Add your middleware logic here

	return next(r)
}
`, pkg, typeName)

	formatted, err := format.Source([]byte(source))
	if err != nil {
		panic("laravel: the middleware stub doesn't parse: " + err.Error())
	}

	return formatted
}
