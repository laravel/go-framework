package laravel

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/console"
)

// webRoutesFile is the route file make:route adds routes to, relative to the
// application's base path.
const webRoutesFile = "routes/web.go"

// routeHandlersDir is where make:route looks for handler packages, relative
// to the application's base path.
const routeHandlersDir = "handlers"

// routeMethods maps each HTTP method make:route accepts to its router method.
var routeMethods = map[string]string{
	"GET":     "Get",
	"POST":    "Post",
	"PUT":     "Put",
	"PATCH":   "Patch",
	"DELETE":  "Delete",
	"OPTIONS": "Options",
}

var handlerRefPattern = regexp.MustCompile(`^([a-z][a-z0-9_]*(?:/[a-z][a-z0-9_]*)*)\.([A-Z][A-Za-z0-9]*)$`)

type makeRouteCommand struct {
	app *App

	name string
}

func (*makeRouteCommand) Name() string        { return "make:route" }
func (*makeRouteCommand) Description() string { return "Add a route to routes/web.go" }

func (*makeRouteCommand) Arguments() []Argument {
	return []Argument{
		{Name: "METHOD", Description: "The route's HTTP method, such as GET or POST", Required: true},
		{Name: "URI", Description: "The route's path, such as /posts/{post}", Required: true},
		{Name: "HANDLER", Description: "The handler, such as posts.Show, or admin/users.Index for a package in a subdirectory", Required: true},
	}
}

func (m *makeRouteCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&m.name, "name", "", "The route's `name`, such as posts.show")
}

func (m *makeRouteCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeRoute(c, c.Args[0], c.Args[1], c.Args[2], m.name)
}

// makeRoute adds a route to the Web function in routes/web.go, before its
// fallback route if it has one, and imports the handler's package.
func (a *App) makeRoute(c *console.Console, method, uri, handler, name string) error {
	method = strings.ToUpper(strings.TrimSpace(method))
	call, ok := routeMethods[method]
	if !ok {
		return fmt.Errorf("method `%s` needs to be GET, POST, PUT, PATCH, DELETE, or OPTIONS", method)
	}
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(uri, "/") || strings.ContainsAny(uri, " \t\r\n") {
		return fmt.Errorf("route path `%s` needs to start with `/` and have no spaces", uri)
	}
	ref := handlerRefPattern.FindStringSubmatch(strings.TrimSpace(handler))
	if ref == nil {
		return fmt.Errorf("handler `%s` needs a package and an exported function, such as `posts.Index` or `admin/users.Show`", handler)
	}
	pkgDir, function := ref[1], ref[2]

	base := a.Config().App.BasePath
	handlerDir := filepath.Join(base, routeHandlersDir, filepath.FromSlash(pkgDir))
	if !declaresFunc(handlerDir, function) {
		return fmt.Errorf("`%s` has no handler `%s`", routeHandlersDir+"/"+pkgDir, function)
	}
	module, err := modulePath(base)
	if err != nil {
		return err
	}

	path := filepath.Join(base, filepath.FromSlash(webRoutesFile))
	source, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("`%s` doesn't exist", webRoutesFile)
	}
	if err != nil {
		return err
	}

	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, path, source, 0)
	if err != nil {
		return fmt.Errorf("`%s` doesn't parse: %w", webRoutesFile, err)
	}
	web := webFunc(parsed)
	if web == nil {
		return fmt.Errorf("`%s` has no `Web` function that takes the router", webRoutesFile)
	}
	router := web.Type.Params.List[0].Names[0].Name
	if registers(web.Body, router, call, uri) {
		return fmt.Errorf("`%s` already has a `%s %s` route", webRoutesFile, method, uri)
	}

	line := fmt.Sprintf("%s.%s(%s, %s.%s)", router, call, strconv.Quote(uri), packageName(handlerDir), function)
	if name = strings.TrimSpace(name); name != "" {
		line += ".Name(" + strconv.Quote(name) + ")"
	}

	offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
	at := offset(web.Body.Rbrace)
	for _, stmt := range web.Body.List {
		if isRouterCall(stmt, router, "Fallback") {
			at = offset(stmt.Pos())
			break
		}
	}
	var edited []byte
	if lineStart := bytes.LastIndexByte(source[:at], '\n') + 1; lineStart > offset(web.Body.Lbrace) {
		edited = slices.Concat(source[:lineStart], []byte("\t"+line+"\n"), source[lineStart:])
	} else {
		edited = slices.Concat(source[:at], []byte("\n\t"+line+"\n"), source[at:])
	}
	if edited, err = addImport(edited, module+"/"+routeHandlersDir+"/"+pkgDir); err != nil {
		return fmt.Errorf("`%s` can't import the handler's package: %w", webRoutesFile, err)
	}
	if err := os.WriteFile(path, edited, 0o644); err != nil {
		return err
	}

	c.Success("Route `" + method + " " + uri + "` added to `" + webRoutesFile + "`.")

	return nil
}

// webFunc returns the routes file's Web function, if it takes the router as
// its first parameter.
func webFunc(file *ast.File) *ast.FuncDecl {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "Web" || fn.Body == nil {
			continue
		}
		if params := fn.Type.Params.List; len(params) > 0 && len(params[0].Names) > 0 {
			return fn
		}
	}

	return nil
}

// registers reports whether body registers a route with the router method
// call, such as Get, for uri.
func registers(body *ast.BlockStmt, router, call, uri string) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		expr, ok := node.(*ast.CallExpr)
		if !ok || found || len(expr.Args) == 0 {
			return !found
		}
		selector, ok := expr.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != call {
			return true
		}
		if receiver, ok := selector.X.(*ast.Ident); !ok || receiver.Name != router {
			return true
		}
		if path, ok := expr.Args[0].(*ast.BasicLit); ok && path.Kind == token.STRING {
			if value, err := strconv.Unquote(path.Value); err == nil && value == uri {
				found = true
			}
		}

		return !found
	})

	return found
}

// isRouterCall reports whether stmt calls method on the router, such as
// route.Fallback(...).
func isRouterCall(stmt ast.Stmt, router, method string) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != method {
		return false
	}
	receiver, ok := selector.X.(*ast.Ident)

	return ok && receiver.Name == router
}

// declaresFunc reports whether the Go files in dir declare a function named
// name.
func declaresFunc(dir, name string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			continue
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
				return true
			}
		}
	}

	return false
}
