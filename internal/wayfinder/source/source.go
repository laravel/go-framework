// Package source reads an application's Go source to find where a handler is
// declared and which models its route parameters bind.
package source

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.laravel.com/str"
)

// modelPackage is the import path of model.FromRoute and model.FromRouteBy.
const modelPackage = "go.laravel.com/model"

// Handler is what the source says about one handler.
type Handler struct {
	// Path is the declaring file relative to the module root, or [unknown]
	// when the handler isn't in the module.
	Path string
	Line int
	// Bindings maps route parameters to the models the handler finds by them.
	Bindings map[string]Binding
	// Ignored reports whether the handler is marked //wayfinder:ignore.
	Ignored bool
}

// Binding is a model found by a route parameter.
type Binding struct {
	// Key is the column the model is found by, such as id or slug.
	Key string
	// Columns maps the model's columns to their TypeScript types.
	Columns map[string]string
}

// Name is a handler's qualified name, as the router records it, in parts.
type Name struct {
	ImportPath string
	// Receiver is a method's receiver type, such as Users for (*Users).Show.
	Receiver string
	Function string
	// Literals locates a function literal within Function: func2.1 is [2 1].
	Literals []int
}

// Module reads the packages of one Go module, each at most once.
type Module struct {
	root     string
	path     string
	fset     *token.FileSet
	packages map[string]*pkg
}

type pkg struct {
	files []*ast.File
	names []string
	// funcs maps Receiver.Function, or .Function without a receiver, to the
	// declaration and the index of its file.
	funcs map[string]funcRef
}

type funcRef struct {
	decl *ast.FuncDecl
	file int
}

func funcKey(receiver, name string) string { return receiver + "." + name }

// maxDepth bounds how far embedded structs and named types are followed.
const maxDepth = 10

// Open returns the module rooted at dir, the directory holding go.mod. A
// directory without go.mod gives a module that knows no handlers.
func Open(dir string) *Module {
	m := &Module{root: dir, fset: token.NewFileSet(), packages: map[string]*pkg{}}
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return m
	}
	for line := range strings.Lines(string(data)) {
		line, _, _ = strings.Cut(line, "//")
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" {
			m.path = strings.Trim(fields[1], "\"`")
			break
		}
	}

	return m
}

// Handler finds the handler a route names, such as app/handlers/users.Show,
// app/handlers.(*Users).Show, or the function literal app/routes.Web.func1.
func (m *Module) Handler(name string) Handler {
	unknown := Handler{Path: "[unknown]"}
	parsed, ok := ParseName(name)
	if !ok {
		return unknown
	}
	p := m.load(parsed.ImportPath)
	if p == nil {
		return unknown
	}

	ref, ok := p.funcs[funcKey(parsed.Receiver, parsed.Function)]
	if !ok {
		return unknown
	}
	var node ast.Node = ref.decl
	if len(parsed.Literals) > 0 {
		literal := findLiteral(ref.decl.Body, parsed.Literals)
		if literal == nil {
			return unknown
		}
		node = literal
	}

	return Handler{
		Path:     p.names[ref.file],
		Line:     m.fset.Position(node.Pos()).Line,
		Bindings: m.bindings(parsed.ImportPath, p.files[ref.file], node),
		Ignored:  hasDirective(docText(ref.decl.Doc), ignoreDirective),
	}
}

// ParseName splits a handler name such as app/handlers.(*Users).Show,
// app/handlers.Pages.Index, or app/routes.Web.func2.1 into its parts. Generic
// type arguments are dropped.
func ParseName(name string) (Name, bool) {
	name = dropTypeArguments(name)
	slash := strings.LastIndexByte(name, '/')
	dot := strings.IndexByte(name[slash+1:], '.')
	if dot < 0 {
		return Name{}, false
	}
	parsed := Name{ImportPath: name[:slash+1+dot]}
	if parsed.ImportPath == "" || strings.ContainsAny(parsed.ImportPath, " *") {
		return Name{}, false
	}

	rest := name[slash+2+dot:]
	if strings.HasPrefix(rest, "(") {
		receiver, after, ok := strings.Cut(rest[1:], ").")
		if !ok {
			return Name{}, false
		}
		parsed.Receiver, rest = strings.TrimPrefix(receiver, "*"), after
	}
	parts := strings.Split(rest, ".")
	if parsed.Receiver == "" && len(parts) > 1 && !strings.HasPrefix(parts[1], "func") {
		parsed.Receiver, parts = parts[0], parts[1:]
	}
	parsed.Function = parts[0]
	if parsed.Function == "" || parsed.Receiver == "" && strings.HasPrefix(rest, "(") {
		return Name{}, false
	}

	for i, part := range parts[1:] {
		if i == 0 {
			var ok bool
			if part, ok = strings.CutPrefix(part, "func"); !ok {
				return Name{}, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 {
			return Name{}, false
		}
		parsed.Literals = append(parsed.Literals, n)
	}

	return parsed, true
}

// dropTypeArguments removes every [...] from a name, as in (*Res[...]).Show.
func dropTypeArguments(name string) string {
	if !strings.Contains(name, "[") {
		return name
	}
	var b strings.Builder
	depth := 0
	for _, r := range name {
		switch {
		case r == '[':
			depth++
		case r == ']':
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}

	return b.String()
}

func (m *Module) load(importPath string) *pkg {
	if p, ok := m.packages[importPath]; ok {
		return p
	}
	m.packages[importPath] = nil
	p := m.parse(importPath)
	m.packages[importPath] = p

	return p
}

// preload parses the packages at importPaths in parallel, as each package
// parses on its own, so load finds them parsed.
func (m *Module) preload(importPaths []string) {
	parsed := make([]*pkg, len(importPaths))
	next := make(chan int)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for i := range next {
				parsed[i] = m.parse(importPaths[i])
			}
		})
	}
	for i, path := range importPaths {
		if _, ok := m.packages[path]; !ok {
			next <- i
		}
	}
	close(next)
	workers.Wait()
	for i, path := range importPaths {
		if _, ok := m.packages[path]; !ok {
			m.packages[path] = parsed[i]
		}
	}
}

// parse reads the package at importPath, or returns nil when the module
// doesn't hold it.
func (m *Module) parse(importPath string) *pkg {
	relative, ok := m.relative(importPath)
	if !ok {
		return nil
	}
	dir := filepath.Join(m.root, filepath.FromSlash(relative))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	p := &pkg{funcs: map[string]funcRef{}}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if match, err := build.Default.MatchFile(dir, name); err != nil || !match {
			continue
		}
		file, err := parser.ParseFile(m.fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				key := funcKey(receiverName(fn), fn.Name.Name)
				if _, seen := p.funcs[key]; !seen {
					p.funcs[key] = funcRef{decl: fn, file: len(p.files)}
				}
			}
		}
		p.files = append(p.files, file)
		p.names = append(p.names, strings.TrimPrefix(relative+"/"+name, "/"))
	}

	return p
}

// relative returns importPath's directory relative to the module root.
func (m *Module) relative(importPath string) (string, bool) {
	if m.path == "" {
		return "", false
	}
	if importPath == m.path {
		return "", true
	}
	rest, ok := strings.CutPrefix(importPath, m.path+"/")

	return rest, ok
}

func (p *pkg) typeSpec(name string) (*ast.TypeSpec, *ast.File) {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				if ts := spec.(*ast.TypeSpec); ts.Name.Name == name {
					return ts, file
				}
			}
		}
	}

	return nil, nil
}

// typeDoc returns the doc comment of type name, which may sit on its type
// declaration when that declares one type.
func (p *pkg) typeDoc(name string) string {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				if ts := spec.(*ast.TypeSpec); ts.Name.Name == name {
					if ts.Doc != nil {
						return docText(ts.Doc)
					}
					if len(gen.Specs) == 1 {
						return docText(gen.Doc)
					}

					return ""
				}
			}
		}
	}

	return ""
}

// constant returns the value of the package's constant name.
func (p *pkg) constant(name string) (ast.Expr, bool) {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, ident := range vs.Names {
					if ident.Name == name && i < len(vs.Values) {
						if vs.Type != nil {
							return &ast.CompositeLit{Type: vs.Type}, true
						}

						return vs.Values[i], true
					}
				}
			}
		}
	}

	return nil, false
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	expr := fn.Recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.IndexExpr:
		expr = t.X
	case *ast.IndexListExpr:
		expr = t.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}

	return ""
}

// findLiteral finds the function literal Go names funcN within body, where
// path such as [2 1] is the second literal, then the first literal inside it.
func findLiteral(body ast.Node, path []int) *ast.FuncLit {
	var found *ast.FuncLit
	count := 0
	ast.Inspect(body, func(node ast.Node) bool {
		if found != nil {
			return false
		}
		lit, ok := node.(*ast.FuncLit)
		if !ok || node == body {
			return true
		}
		count++
		if count == path[0] {
			found = lit
		}

		return false
	})
	if found == nil || len(path) == 1 {
		return found
	}

	return findLiteral(found, path[1:])
}

// bindings finds the calls in node that look a model up by a route
// parameter, such as model.FromRoute[T](r, "post").
func (m *Module) bindings(importPath string, file *ast.File, node ast.Node) map[string]Binding {
	modelName := importName(file, modelPackage)
	if modelName == "" {
		return nil
	}

	found := map[string]Binding{}
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		model := routeLookup(call, modelName)
		if model == nil {
			return true
		}
		param, ok := stringArg(call, 1)
		if !ok {
			return true
		}
		column, _ := stringArg(call, 2)
		found[param] = m.binding(importPath, file, model, column)

		return true
	})

	return found
}

// routeLookup returns the model a FromRoute or FromRouteBy call finds, either
// model.FromRoute[T](r, "post") or a builder's FromRoute(r, "post").
func routeLookup(call *ast.CallExpr, modelName string) ast.Expr {
	switch fun := call.Fun.(type) {
	case *ast.IndexExpr:
		if isModelFunc(fun.X, modelName, "FromRoute", "FromRouteBy") {
			return fun.Index
		}
	case *ast.SelectorExpr:
		if fun.Sel.Name == "FromRoute" || fun.Sel.Name == "FromRouteBy" {
			return builderModel(fun.X, modelName)
		}
	}

	return nil
}

// builderModel follows a builder chain back to the model.Query[T] or
// model.Related[T] call that starts it, and returns T.
func builderModel(expr ast.Expr, modelName string) ast.Expr {
	for {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil
		}
		switch fun := call.Fun.(type) {
		case *ast.IndexExpr:
			if isModelFunc(fun.X, modelName, "Query", "Related") {
				return fun.Index
			}

			return nil
		case *ast.IndexListExpr:
			if isModelFunc(fun.X, modelName, "Related") {
				return fun.Indices[0]
			}

			return nil
		case *ast.SelectorExpr:
			expr = fun.X
		default:
			return nil
		}
	}
}

func isModelFunc(expr ast.Expr, modelName string, names ...string) bool {
	sel, ok := expr.(*ast.SelectorExpr)

	return ok && isIdent(sel.X, modelName) && slices.Contains(names, sel.Sel.Name)
}

func (m *Module) binding(current string, file *ast.File, model ast.Expr, column string) Binding {
	importPath, typeName := typeOf(file, model)
	if importPath == "" {
		importPath = current
	}
	p := m.load(importPath)
	if column == "" {
		column = "id"
		if p != nil {
			column = routeKeyName(p, typeName)
		}
	}
	if p == nil {
		return Binding{Key: column}
	}

	columns := map[string]string{}
	m.columns(p, importPath, typeName, "", columns, 0)

	return Binding{Key: column, Columns: columns}
}

// typeOf returns the import path and name of a type expression such as
// models.Post.
func typeOf(file *ast.File, expr ast.Expr) (string, string) {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		ident, ok := t.X.(*ast.Ident)
		if !ok {
			return "", ""
		}

		return importPathOf(file, ident.Name), t.Sel.Name
	case *ast.Ident:
		return "", t.Name
	}

	return "", ""
}

// routeKeyName returns the column the RouteKeyName method of typeName
// returns, or id.
func routeKeyName(p *pkg, typeName string) string {
	ref, ok := p.funcs[funcKey(typeName, "RouteKeyName")]
	if !ok || len(ref.decl.Body.List) != 1 {
		return "id"
	}
	ret, ok := ref.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return "id"
	}
	if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if column, err := strconv.Unquote(lit.Value); err == nil {
			return column
		}
	}

	return "id"
}

// columns adds the columns of struct type name to out with their TypeScript
// types, following the rules of go.laravel.com/db.Fields.
func (m *Module) columns(p *pkg, importPath, name, prefix string, out map[string]string, depth int) {
	spec, file := p.typeSpec(name)
	if spec == nil || depth > maxDepth {
		return
	}
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return
	}

	for _, field := range st.Fields.List {
		tag, options := structTag(field)
		if _, relationship := tag.Lookup("model"); options.column == "-" || relationship {
			continue
		}
		names := field.Names
		if len(names) == 0 {
			embedded := embeddedName(field.Type)
			_, pointer := field.Type.(*ast.StarExpr)
			allocatable := embedded.IsExported() || !pointer
			if q, path, typeName := m.named(p, importPath, file, field.Type); q != nil && options.column == "" && allocatable {
				m.columns(q, path, typeName, prefix, out, depth+1)
				continue
			}
			names = []*ast.Ident{embedded}
		}

		for _, ident := range names {
			if !ident.IsExported() {
				continue
			}
			column := options.column
			if column == "" {
				column = str.Snake(ident.Name)
			}
			if options.embed {
				if q, path, typeName := m.named(p, importPath, file, field.Type); q != nil {
					m.columns(q, path, typeName, prefix+column+"_", out, depth+1)
				}
				continue
			}
			out[prefix+column] = m.typeScript(p, importPath, file, field.Type, depth)
		}
	}
}

type dbOptions struct {
	column string
	embed  bool
}

func structTag(field *ast.Field) (reflect.StructTag, dbOptions) {
	if field.Tag == nil {
		return "", dbOptions{}
	}
	tag, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return "", dbOptions{}
	}
	column, options, _ := strings.Cut(reflect.StructTag(tag).Get("db"), ",")

	return reflect.StructTag(tag), dbOptions{column: column, embed: slices.Contains(strings.Split(options, ","), "embed")}
}

// embeddedName returns the field name Go gives an embedded type.
func embeddedName(expr ast.Expr) *ast.Ident {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel
	case *ast.Ident:
		return t
	}

	return ast.NewIdent("_")
}

// named resolves a type expression to the module package declaring it, or
// returns a nil package for builtin types and types outside the module.
func (m *Module) named(p *pkg, importPath string, file *ast.File, expr ast.Expr) (*pkg, string, string) {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.Ident:
		if spec, _ := p.typeSpec(t.Name); spec != nil {
			return p, importPath, t.Name
		}
	case *ast.SelectorExpr:
		ident, ok := t.X.(*ast.Ident)
		if !ok {
			break
		}
		path := importPathOf(file, ident.Name)
		if q := m.load(path); q != nil {
			if spec, _ := q.typeSpec(t.Sel.Name); spec != nil {
				return q, path, t.Sel.Name
			}
		}
	}

	return nil, "", ""
}

// typeScript returns the TypeScript type of a column's Go type, mapped as PHP
// Wayfinder maps database column types. Named types map as their underlying
// type does.
func (m *Module) typeScript(p *pkg, importPath string, file *ast.File, expr ast.Expr, depth int) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return m.typeScript(p, importPath, file, t.X, depth)
	case *ast.Ident:
		switch t.Name {
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
			return "number"
		case "bool":
			return "boolean"
		}
	case *ast.SelectorExpr:
		if isSQL(file, t.X) {
			switch t.Sel.Name {
			case "NullInt64", "NullInt32", "NullInt16", "NullByte", "NullFloat64":
				return "number"
			case "NullBool":
				return "boolean"
			}
		}
	case *ast.IndexExpr:
		if sel, ok := t.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Null" && isSQL(file, sel.X) {
			return m.typeScript(p, importPath, file, t.Index, depth)
		}
	}

	if q, path, name := m.named(p, importPath, file, expr); q != nil && depth < maxDepth {
		spec, declaring := q.typeSpec(name)

		return m.typeScript(q, path, declaring, spec.Type, depth+1)
	}

	return "string"
}

func isSQL(file *ast.File, expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)

	return ok && importPathOf(file, ident.Name) == "database/sql"
}

func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err != nil || p != path {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}

		return path[strings.LastIndexByte(path, '/')+1:]
	}

	return ""
}

func importPathOf(file *ast.File, name string) string {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		local := path[strings.LastIndexByte(path, '/')+1:]
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == name {
			return path
		}
	}

	return ""
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)

	return ok && ident.Name == name
}

func stringArg(call *ast.CallExpr, i int) (string, bool) {
	if len(call.Args) <= i {
		return "", false
	}
	lit, ok := call.Args[i].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)

	return value, err == nil
}
