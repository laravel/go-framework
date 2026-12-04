package laravel

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.laravel.com/console"
)

// viewsDir is where make:view writes views, relative to the application's
// base path.
const viewsDir = "resources/views"

var viewNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(/[a-z0-9][a-z0-9_-]*)*$`)

type makeViewCommand struct{ app *App }

func (*makeViewCommand) Name() string        { return "make:view" }
func (*makeViewCommand) Description() string { return "Create a view" }

func (*makeViewCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The view's name, such as about, or posts/index or posts.index for a view in a subdirectory",
		Required:    true,
	}}
}

func (m *makeViewCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeView(c, c.Args[0])
}

// makeView writes an HTML template to the views directory. A dot in name
// separates directories, as in posts.index.
func (a *App) makeView(c *console.Console, name string) error {
	view := strings.ReplaceAll(strings.TrimSpace(name), ".", "/")
	if !viewNamePattern.MatchString(view) {
		return fmt.Errorf("view name `%s` needs lowercase letters, digits, dashes, and underscores, such as `posts/index`", name)
	}

	path := filepath.Join(a.Config().App.BasePath, viewsDir, filepath.FromSlash(view)+".html")
	display := filepath.ToSlash(filepath.Join(viewsDir, view+".html"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	err := createFile(path, fmt.Appendf(nil, "{{/* The %s view. */}}\n<div>\n</div>\n", view))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a view already exists in `%s`", display)
	}
	if err != nil {
		return err
	}

	c.Success("View created at `" + display + "`.")

	return nil
}
