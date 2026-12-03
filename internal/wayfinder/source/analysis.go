package source

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Types is what the application's source tells its TypeScript.
type Types struct {
	// Decls are the declarations of the application's types, sorted by
	// package and name.
	Decls []Decl
	// Pages are the Inertia pages the handlers render, by component.
	Pages []Page
	// Shared is the type of the props every Inertia page receives, or ""
	// when the application shares none.
	Shared string
	// AllErrors reports whether pages receive every message of a field.
	AllErrors bool
	// Channels are the broadcast channels the application authorizes, such
	// as orders.{order}.
	Channels []string
	// Events are the events the application broadcasts.
	Events []Event
	// Requests maps a handler, such as app/handlers/settings.Profile.Update,
	// to the type of the input it decodes.
	Requests map[string]string
	// Handlers lists every function that takes a *web.Request.
	Handlers []string
}

// Page is an Inertia component and the type of the props it receives.
type Page struct {
	Component string
	// Props is the type of the props, or "" when the page receives none.
	Props string
	// See names the function that renders it.
	See string
}

// Event is a broadcast event by the name Echo listens for.
type Event struct {
	Name, Payload, See string
	// Path and Line locate the event's type.
	Path string
	Line int
}

// TypeOptions chooses which types [Module.Types] looks for. Its zero value
// looks for all of them in the whole module.
type TypeOptions struct {
	// SkipModels doesn't look for the models handlers query, and SkipEnums
	// for the exported enums. A type something else refers to is still
	// declared.
	SkipModels, SkipEnums bool
	// SkipShared, SkipChannels, and SkipEvents don't look for the props
	// every Inertia page receives, the broadcast channels, or the
	// broadcast events.
	SkipShared, SkipChannels, SkipEvents bool
	// AppPaths limits the packages read to those in these directories,
	// absolute or relative to the module's root.
	AppPaths []string
}

type analysis struct {
	m       *Module
	options TypeOptions
	decls   map[typeKey]*declState
	order   []typeKey
	// expanding holds the types being written inline.
	expanding map[typeKey]bool
	errs      []error
}

// inputMethods are the generic *web.Request methods that decode input.
var inputMethods = []string{"Validate", "ValidateIn", "Query", "Bind", "JSON"}

// intoMethods are their forms that decode into a pointer.
var intoMethods = []string{"ValidateInto", "QueryInto", "BindInto", "JSONInto"}

// Types reads the module's packages and returns their TypeScript.
func (m *Module) Types(options TypeOptions) (Types, error) {
	for _, dir := range options.AppPaths {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(m.root, dir)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return Types{}, fmt.Errorf("the app path %s isn't a directory", dir)
		}
	}
	a := &analysis{m: m, options: options, decls: map[typeKey]*declState{}, expanding: map[typeKey]bool{}}
	out := Types{Requests: map[string]string{}}
	var forwards []forward
	var shares []share
	paths := m.packagePaths(options.AppPaths)
	m.preload(paths)
	for _, path := range paths {
		p := m.load(path)
		if p == nil {
			continue
		}
		for _, file := range p.files {
			s := scope{p: p, path: path, file: file}
			a.typeRoots(s, file)
			for _, decl := range file.Decls {
				if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR && !options.SkipShared {
					shares = append(shares, a.shares(fnScope{s: s, typ: &ast.FuncType{Params: &ast.FieldList{}}}, gen)...)
				}
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				f := fnScope{s: s, typ: fn.Type, body: fn.Body, recv: fn.Recv}
				see := path + "." + qualifiedName(fn)
				a.methodRoots(s, fn)
				if takesRequest(file, fn) {
					out.Handlers = append(out.Handlers, see)
				}
				if request := a.bodyRoots(f, fn.Body); request != "" {
					out.Requests[see] = request
				}
				pages, fw := a.pages(f, fn, see)
				out.Pages = append(out.Pages, pages...)
				forwards = append(forwards, fw...)
				if !options.SkipChannels {
					out.Channels = append(out.Channels, channels(file, fn)...)
				}
				if !options.SkipShared {
					shares = append(shares, a.shares(f, fn.Body)...)
				}
				if options.SkipEvents {
					continue
				}
				if event, ok := a.event(s, fn); ok {
					out.Events = append(out.Events, event)
				}
			}
		}
	}
	out.Pages = append(out.Pages, a.forwarded(forwards)...)
	out.Shared, out.AllErrors = a.sharedProps(shares)

	for _, key := range a.order {
		out.Decls = append(out.Decls, a.decls[key].Decl)
	}
	slices.SortStableFunc(out.Decls, func(x, y Decl) int {
		return cmp.Or(cmp.Compare(x.ImportPath, y.ImportPath), cmp.Compare(x.Name, y.Name))
	})
	for i := 1; i < len(out.Decls); i++ {
		if x, y := out.Decls[i-1], out.Decls[i]; x.ImportPath == y.ImportPath && x.Name == y.Name {
			a.errs = append(a.errs, fmt.Errorf("two types in %s would both be %s in TypeScript: give one of them another name with %s", x.ImportPath, x.Name, strings.TrimSpace(renameDirective)))
		}
	}
	a.errs = append(a.errs, shadowing(out)...)

	return out, errors.Join(a.errs...)
}

// takesRequest reports whether fn's only parameter is a *web.Request.
func takesRequest(file *ast.File, fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Request" {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)

	return ok && importPathOf(file, ident.Name) == webPackage
}

// handlerPackage is the import path of a handler such as app/handlers.Show.
func handlerPackage(handler string) string {
	slash := strings.LastIndexByte(handler, '/')
	if dot := strings.IndexByte(handler[slash+1:], '.'); dot >= 0 {
		return handler[:slash+1+dot]
	}

	return handler
}

// shadowed are the TypeScript globals generated types use.
var shadowed = regexp.MustCompile(`(^|[^.\w$])(Record|File)\b`)

// shadowing rejects a type named Record or File whose namespace, or one
// within it, uses the global of that name, which the type would hide.
func shadowing(t Types) []error {
	var errs []error
	for _, d := range t.Decls {
		if d.Name != "Record" && d.Name != "File" {
			continue
		}
		within := func(path string) bool { return path == d.ImportPath || strings.HasPrefix(path, d.ImportPath+"/") }
		uses := func(ts string) bool {
			for _, m := range shadowed.FindAllStringSubmatch(Refs(ts, func(string, string) string { return "" }), -1) {
				if m[2] == d.Name {
					return true
				}
			}

			return false
		}
		used := slices.ContainsFunc(t.Decls, func(o Decl) bool { return within(o.ImportPath) && uses(o.Type) })
		// A handler's Request is in its package's namespace, and is a Record
		// when the handler decodes no input.
		for handler, request := range t.Requests {
			used = used || within(handlerPackage(handler)) && uses(request)
		}
		used = used || d.Name == "Record" && slices.ContainsFunc(t.Handlers, func(h string) bool { return within(handlerPackage(h)) })
		if used {
			errs = append(errs, fmt.Errorf("%s.%s would hide TypeScript's %s in its namespace: give it another name with %s", d.ImportPath, d.Name, d.Name, strings.TrimSpace(renameDirective)))
		}
	}

	return errs
}

// packagePaths lists the import paths of the module's packages, leaving out
// testdata, vendor, node_modules, hidden directories, and nested modules.
func (m *Module) packagePaths(within []string) []string {
	if m.path == "" {
		return nil
	}
	dirs := make([]string, len(within))
	for i, dir := range within {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(m.root, dir)
		}
		dirs[i] = filepath.Clean(dir)
	}
	inside := func(dir string) bool {
		return len(dirs) == 0 || slices.ContainsFunc(dirs, func(d string) bool {
			rel, err := filepath.Rel(d, dir)

			return err == nil && filepath.IsLocal(rel)
		})
	}
	var paths []string
	_ = filepath.WalkDir(m.root, func(dir string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return nil
		}
		name := entry.Name()
		if dir != m.root {
			if name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(m.root, dir)
		if err != nil || !inside(filepath.Clean(dir)) {
			return nil
		}
		path := m.path
		if rel != "." {
			path += "/" + filepath.ToSlash(rel)
		}
		paths = append(paths, path)

		return nil
	})

	return paths
}

func qualifiedName(fn *ast.FuncDecl) string {
	if receiver := receiverName(fn); receiver != "" {
		return receiver + "." + fn.Name.Name
	}

	return fn.Name.Name
}

// typeRoots declares the types marked //wayfinder:type and every exported
// enum, as PHP Wayfinder declares every enum of the application.
func (a *analysis) typeRoots(s scope, file *ast.File) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts := spec.(*ast.TypeSpec)
			if ts.TypeParams != nil {
				continue
			}
			_, isEnum := enum(s.p, ts)
			if isEnum && ts.Name.IsExported() && !a.options.SkipEnums || hasDirective(s.p.typeDoc(ts.Name.Name), typeDirective) {
				a.declare(s, s.p, s.path, ts.Name.Name)
			}
		}
	}
}

// methodRoots declares Inertia page structs and broadcast events.
func (a *analysis) methodRoots(s scope, fn *ast.FuncDecl) {
	if fn.Recv == nil || fn.Name.Name != "Component" && (fn.Name.Name != "BroadcastOn" || a.options.SkipEvents) {
		return
	}
	if name := receiverName(fn); name != "" {
		if spec, _ := s.p.typeSpec(name); spec != nil && spec.TypeParams == nil {
			a.declare(s, s.p, s.path, name)
		}
	}
}

// bodyRoots declares the models a function queries and the input it
// decodes, and returns the type of the first input.
func (a *analysis) bodyRoots(f fnScope, body ast.Node) string {
	modelName := importName(f.s.file, modelPackage)
	request := ""
	input := func(s scope, expr ast.Expr) {
		s.input = true
		if ts := a.typeScript(s, expr); request == "" {
			request = ts
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IndexExpr:
			a.genericRoot(f, node.X, []ast.Expr{node.Index}, modelName, input)
		case *ast.IndexListExpr:
			a.genericRoot(f, node.X, node.Indices, modelName, input)
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok || !slices.Contains(intoMethods, sel.Sel.Name) || len(node.Args) == 0 || !a.isRequest(f, sel.X) {
				return true
			}
			if ref, ok := node.Args[0].(*ast.UnaryExpr); ok && ref.Op == token.AND {
				if t, ok := a.goType(f, ref.X, 0); ok && t.expr != nil {
					input(t.s, t.expr)
				}
			}
		}

		return true
	})

	return request
}

func (a *analysis) genericRoot(f fnScope, x ast.Expr, args []ast.Expr, modelName string, input func(scope, ast.Expr)) {
	sel, ok := x.(*ast.SelectorExpr)
	if !ok {
		return
	}
	if modelName != "" && isIdent(sel.X, modelName) {
		if a.options.SkipModels {
			return
		}
		for _, arg := range args {
			a.typeScript(f.s, arg)
		}

		return
	}
	if slices.Contains(inputMethods, sel.Sel.Name) && len(args) == 1 && a.isRequest(f, sel.X) {
		input(f.s, args[0])
	}
}

// isRequest reports whether expr is a *web.Request.
func (a *analysis) isRequest(f fnScope, expr ast.Expr) bool {
	t, ok := a.goType(f, expr, 0)
	if !ok || t.expr == nil {
		return false
	}
	sel, ok := deref(t.expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Request" {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)

	return ok && importPathOf(t.s.file, ident.Name) == webPackage
}

// required returns the JSON names of the fields an input type's Rules
// method marks rule.Required.
func (a *analysis) required(p *pkg, name string, st *ast.StructType) map[string]bool {
	ref, ok := p.funcs[funcKey(name, "Rules")]
	if !ok || ref.decl.Recv == nil || len(ref.decl.Recv.List[0].Names) == 0 {
		return nil
	}
	receiver := ref.decl.Recv.List[0].Names[0].Name
	goNames := map[string]bool{}
	ast.Inspect(ref.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Field" {
			return true
		}
		ref, ok := call.Args[0].(*ast.UnaryExpr)
		if !ok || ref.Op != token.AND {
			return true
		}
		target, ok := ref.X.(*ast.SelectorExpr)
		if !ok || !isIdent(target.X, receiver) {
			return true
		}
		for _, rule := range call.Args[1:] {
			if sel, ok := rule.(*ast.SelectorExpr); ok && sel.Sel.Name == "Required" {
				goNames[target.Sel.Name] = true
			}
		}

		return true
	})

	required := map[string]bool{}
	for _, f := range st.Fields.List {
		jsonName, _ := jsonTag(f)
		for _, ident := range f.Names {
			if goNames[ident.Name] {
				required[cmp.Or(jsonName, ident.Name)] = true
			}
		}
	}

	return required
}

// fnScope is a function whose expressions are being typed.
type fnScope struct {
	s    scope
	typ  *ast.FuncType
	body *ast.BlockStmt
	recv *ast.FieldList
}

// typed is the type of an expression: a Go type read in a scope, a
// TypeScript type, or a model query builder of the type in builder.
type typed struct {
	expr    ast.Expr
	s       scope
	ts      string
	builder ast.Expr
}

func (a *analysis) render(t typed) string {
	switch {
	case t.ts != "":
		return t.ts
	case t.expr != nil:
		s := t.s
		s.input = false

		return a.typeScript(s, t.expr)
	}

	return "unknown"
}

// goType returns the type of an expression in f, as far as the source
// alone tells it.
func (a *analysis) goType(f fnScope, expr ast.Expr, depth int) (typed, bool) {
	if depth > maxDepth {
		return typed{}, false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return a.goType(f, e.X, depth+1)
	case *ast.BasicLit:
		switch e.Kind {
		case token.STRING:
			return typed{ts: "string"}, true
		case token.INT, token.FLOAT, token.CHAR:
			return typed{ts: "number"}, true
		}
	case *ast.CompositeLit:
		if e.Type != nil {
			return typed{expr: e.Type, s: f.s}, true
		}
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return a.goType(f, e.X, depth+1)
		}
	case *ast.StarExpr:
		t, ok := a.goType(f, e.X, depth+1)
		if ok && t.expr != nil {
			if star, isStar := t.expr.(*ast.StarExpr); isStar {
				t.expr = star.X
			}
		}

		return t, ok
	case *ast.Ident:
		return a.identType(f, e, depth)
	case *ast.SelectorExpr:
		return a.selectorType(f, e, depth)
	case *ast.CallExpr:
		results := a.results(f, e, depth)
		if len(results) > 0 {
			return results[0], true
		}
	case *ast.IndexExpr:
		t, ok := a.goType(f, e.X, depth+1)
		if ok && t.expr != nil {
			switch c := deref(t.expr).(type) {
			case *ast.ArrayType:
				return typed{expr: c.Elt, s: t.s}, true
			case *ast.MapType:
				return typed{expr: c.Value, s: t.s}, true
			}
		}
	}

	return typed{}, false
}

func deref(expr ast.Expr) ast.Expr {
	if star, ok := expr.(*ast.StarExpr); ok {
		return star.X
	}

	return expr
}

// identType finds an identifier's type from its declaration in f: a local
// variable, a parameter, the receiver, or a constant of the package.
func (a *analysis) identType(f fnScope, ident *ast.Ident, depth int) (typed, bool) {
	switch ident.Name {
	case "true", "false":
		return typed{ts: "boolean"}, true
	case "nil":
		return typed{ts: "null"}, true
	}

	var found typed
	ok := false
	if f.body != nil {
		ast.Inspect(f.body, func(n ast.Node) bool {
			if ok || n == nil {
				return false
			}
			switch stmt := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				if stmt.Tok != token.DEFINE {
					return true
				}
				for i, lhs := range stmt.Lhs {
					if !isIdent(lhs, ident.Name) {
						continue
					}
					if len(stmt.Rhs) == len(stmt.Lhs) {
						found, ok = a.goType(f, stmt.Rhs[i], depth+1)
					} else if call, isCall := stmt.Rhs[0].(*ast.CallExpr); isCall {
						if results := a.results(f, call, depth+1); i < len(results) {
							found, ok = results[i], true
						}
					}

					return false
				}
			case *ast.ValueSpec:
				for i, name := range stmt.Names {
					if name.Name != ident.Name {
						continue
					}
					if stmt.Type != nil {
						found, ok = typed{expr: stmt.Type, s: f.s}, true
					} else if i < len(stmt.Values) {
						found, ok = a.goType(f, stmt.Values[i], depth+1)
					}

					return false
				}
			}

			return true
		})
	}
	if ok {
		return found, true
	}
	for _, list := range []*ast.FieldList{f.recv, f.typ.Params} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				if name.Name == ident.Name {
					return typed{expr: field.Type, s: f.s}, true
				}
			}
		}
	}
	if value, ok := f.s.p.constant(ident.Name); ok {
		return a.goType(fnScope{s: f.s, typ: &ast.FuncType{Params: &ast.FieldList{}}}, value, depth+1)
	}

	return typed{}, false
}

// selectorType returns the type of x.Field, or of a package's constant.
func (a *analysis) selectorType(f fnScope, sel *ast.SelectorExpr, depth int) (typed, bool) {
	if ident, ok := sel.X.(*ast.Ident); ok {
		if path := importPathOf(f.s.file, ident.Name); path != "" {
			q := a.m.load(path)
			if q == nil {
				return typed{}, false
			}
			value, ok := q.constant(sel.Sel.Name)
			if !ok {
				return typed{}, false
			}

			return a.goType(fnScope{s: scope{p: q, path: path, file: q.files[0]}, typ: &ast.FuncType{Params: &ast.FieldList{}}}, value, depth+1)
		}
	}
	t, ok := a.goType(f, sel.X, depth+1)
	if !ok || t.expr == nil {
		return typed{}, false
	}
	q, path, name := a.m.named(t.s.p, t.s.path, t.s.file, t.expr)
	if q == nil {
		return typed{}, false
	}

	return a.fieldType(q, path, name, sel.Sel.Name, depth)
}

func (a *analysis) fieldType(p *pkg, path, typeName, fieldName string, depth int) (typed, bool) {
	spec, file := p.typeSpec(typeName)
	st, ok := spec.Type.(*ast.StructType)
	if !ok || depth > maxDepth {
		return typed{}, false
	}
	for _, f := range st.Fields.List {
		for _, ident := range f.Names {
			if ident.Name == fieldName {
				return typed{expr: f.Type, s: scope{p: p, path: path, file: file}}, true
			}
		}
	}
	for _, f := range st.Fields.List {
		if len(f.Names) > 0 {
			continue
		}
		if q, qPath, name := a.m.named(p, path, file, f.Type); q != nil {
			if t, ok := a.fieldType(q, qPath, name, fieldName, depth+1); ok {
				return t, true
			}
		}
	}

	return typed{}, false
}

// builderResults maps a model query builder's methods to what they return,
// where T is the model. Other methods return the builder.
var builderResults = map[string]string{
	"Get": "[]T", "FindMany": "[]T", "First": "T", "Find": "T", "Sole": "T", "FromRoute": "T", "FromRouteBy": "T",
	"Count": "number", "CountDistinct": "number", "Exists": "boolean", "Update": "number", "Delete": "number",
	"Increment": "number", "Decrement": "number", "ToSQL": "string",
	"Paginate": "Paginator", "SimplePaginate": "SimplePaginator", "CursorPaginate": "CursorPaginator",
}

// modelResults maps go.laravel.com/model's generic functions to what they
// return.
var modelResults = map[string]string{
	"FromRoute": "T", "FromRouteBy": "T", "Find": "T", "Fresh": "T", "Replicate": "T", "FirstOrCreate": "T",
	"UpdateOrCreate": "T", "FindMany": "[]T", "Query": "builder", "Related": "builder",
}

// results returns the types a call returns.
func (a *analysis) results(f fnScope, call *ast.CallExpr, depth int) []typed {
	if depth > maxDepth {
		return nil
	}
	fun := call.Fun
	var typeArgs []ast.Expr
	switch g := fun.(type) {
	case *ast.IndexExpr:
		fun, typeArgs = g.X, []ast.Expr{g.Index}
	case *ast.IndexListExpr:
		fun, typeArgs = g.X, g.Indices
	}

	switch fn := fun.(type) {
	case *ast.Ident:
		if t, ok := builtin(fn.Name); ok && len(call.Args) == 1 {
			return []typed{{ts: t}}
		}
		if fn.Name == "len" || fn.Name == "cap" {
			return []typed{{ts: "number"}}
		}
		if ref, ok := f.s.p.funcs[funcKey("", fn.Name)]; ok {
			return a.declaredResults(f.s, ref.decl)
		}
	case *ast.SelectorExpr:
		if ident, ok := fn.X.(*ast.Ident); ok {
			if path := importPathOf(f.s.file, ident.Name); path != "" {
				return a.packageResults(f, path, fn.Sel.Name, typeArgs)
			}
		}
		if len(typeArgs) == 1 && slices.Contains(inputMethods, fn.Sel.Name) && a.isRequest(f, fn.X) {
			return []typed{{expr: typeArgs[0], s: f.s}}
		}
		t, ok := a.goType(f, fn.X, depth+1)
		if !ok {
			return nil
		}
		if t.builder != nil {
			return a.builderCall(t, fn.Sel.Name)
		}
		if t.expr == nil {
			return nil
		}
		q, path, name := a.m.named(t.s.p, t.s.path, t.s.file, t.expr)
		if q == nil {
			return nil
		}
		if ref, ok := q.funcs[funcKey(name, fn.Sel.Name)]; ok {
			return a.declaredResults(scope{p: q, path: path, file: q.files[ref.file]}, ref.decl)
		}
	case *ast.FuncLit:
		return a.declaredResultsOf(f.s, fn.Type)
	}

	return nil
}

func (a *analysis) packageResults(f fnScope, path, name string, typeArgs []ast.Expr) []typed {
	if q := a.m.load(path); q != nil {
		if ref, ok := q.funcs[funcKey("", name)]; ok && ref.decl.Type.TypeParams == nil {
			return a.declaredResults(scope{p: q, path: path, file: q.files[ref.file]}, ref.decl)
		}

		return nil
	}
	switch path {
	case modelPackage:
		if len(typeArgs) == 0 {
			return nil
		}
		model := typeArgs[0]
		switch modelResults[name] {
		case "T":
			return []typed{{expr: model, s: f.s}}
		case "[]T":
			return []typed{{expr: &ast.ArrayType{Elt: model}, s: f.s}}
		case "builder":
			return []typed{{builder: model, s: f.s}}
		}
	case "fmt":
		if strings.HasPrefix(name, "Sprint") {
			return []typed{{ts: "string"}}
		}
	case "strconv":
		if name == "Itoa" || strings.HasPrefix(name, "Format") || strings.HasPrefix(name, "Quote") {
			return []typed{{ts: "string"}}
		}
	case "strings":
		return []typed{{ts: "string"}}
	case "time":
		if name == "Now" {
			return []typed{{ts: "string"}}
		}
	}

	return nil
}

func (a *analysis) builderCall(t typed, method string) []typed {
	result, ok := builderResults[method]
	if !ok {
		return []typed{t}
	}
	element := func() string { return a.render(typed{expr: t.builder, s: t.s}) }
	switch result {
	case "T":
		return []typed{{expr: t.builder, s: t.s}}
	case "[]T":
		return []typed{{expr: &ast.ArrayType{Elt: t.builder}, s: t.s}}
	case "Paginator", "SimplePaginator", "CursorPaginator":
		return []typed{{ts: paginatorOf(result, element())}}
	}

	return []typed{{ts: result}}
}

func (a *analysis) declaredResults(s scope, decl *ast.FuncDecl) []typed {
	if decl.Type.TypeParams != nil {
		return nil
	}

	return a.declaredResultsOf(s, decl.Type)
}

func (a *analysis) declaredResultsOf(s scope, typ *ast.FuncType) []typed {
	if typ.Results == nil {
		return nil
	}
	var out []typed
	for _, field := range typ.Results.List {
		count := max(len(field.Names), 1)
		for range count {
			out = append(out, typed{expr: field.Type, s: s})
		}
	}

	return out
}

// value returns the TypeScript type of a value an Inertia page or event
// sends, and whether the page may leave it out.
func (a *analysis) value(f fnScope, expr ast.Expr) (string, bool) {
	if lit, ok := expr.(*ast.CompositeLit); ok && a.isProps(f.s, lit.Type) {
		return a.propsType(f, []*ast.CompositeLit{lit}), false
	}
	if ts, optional, ok := a.wrapped(f, expr); ok {
		return ts, optional
	}
	if lit, ok := expr.(*ast.FuncLit); ok {
		if results := a.declaredResultsOf(f.s, lit.Type); len(results) > 0 {
			return a.render(results[0]), false
		}
	}
	t, ok := a.goType(f, expr, 0)
	if !ok {
		return "unknown", false
	}

	return a.render(t), false
}

// wrapped returns the type of a value an inertia prop helper wraps, such
// as inertia.Defer(fn), and whether the first response leaves it out.
func (a *analysis) wrapped(f fnScope, expr ast.Expr) (string, bool, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return "", false, false
	}
	fun := call.Fun
	if index, ok := fun.(*ast.IndexExpr); ok {
		fun = index.X
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return "", false, false
	}
	if ident, ok := sel.X.(*ast.Ident); ok && importPathOf(f.s.file, ident.Name) == inertiaPackage {
		if len(call.Args) == 0 {
			return "unknown", false, true
		}
		switch sel.Sel.Name {
		case "Lazy", "Optional", "Defer":
			ts := a.lazyResult(f, call.Args[0])

			return ts, sel.Sel.Name != "Lazy", true
		case "Always", "Merge", "DeepMerge", "Once", "Scroll", "Live":
			ts, optional := a.value(f, call.Args[0])

			return ts, optional, true
		}

		return "", false, false
	}
	// A prop's chained options, such as inertia.Merge(v).MatchOn("id"),
	// keep its value.
	return a.wrapped(f, sel.X)
}

// lazyResult returns what a lazy prop's function returns.
func (a *analysis) lazyResult(f fnScope, fn ast.Expr) string {
	switch e := fn.(type) {
	case *ast.FuncLit:
		if results := a.declaredResultsOf(f.s, e.Type); len(results) > 0 {
			return a.render(results[0])
		}
	case *ast.SelectorExpr, *ast.Ident:
		if results := a.results(f, &ast.CallExpr{Fun: e}, 0); len(results) > 0 {
			return a.render(results[0])
		}
	}

	return "unknown"
}

func (a *analysis) isProps(s scope, typ ast.Expr) bool {
	switch t := typ.(type) {
	case *ast.SelectorExpr:
		ident, ok := t.X.(*ast.Ident)

		return ok && t.Sel.Name == "Props" && importPathOf(s.file, ident.Name) == inertiaPackage
	case *ast.MapType:
		return isIdent(t.Key, "string")
	}

	return false
}

// propEntry is a key of an object built from props, which dotted keys nest.
type propEntry struct {
	key      string
	ts       string
	optional bool
	children []*propEntry
}

func (e *propEntry) child(key string) *propEntry {
	for _, c := range e.children {
		if c.key == key {
			return c
		}
	}
	c := &propEntry{key: key}
	e.children = append(e.children, c)

	return c
}

func (e *propEntry) set(key, ts string, optional bool) {
	parts := strings.Split(key, ".")
	node := e
	for _, part := range parts {
		node = node.child(part)
	}
	node.ts, node.optional, node.children = ts, optional, nil
}

func (e *propEntry) String() string {
	if len(e.children) == 0 {
		return cmp.Or(e.ts, "Record<string, never>")
	}
	properties := make([]string, len(e.children))
	for i, c := range e.children {
		properties[i] = property(c.key, c.String(), c.optional)
	}

	return objectType(properties)
}

// propsType returns the type of the props that literals set.
func (a *analysis) propsType(f fnScope, lits []*ast.CompositeLit) string {
	root := &propEntry{}
	for _, lit := range lits {
		a.addProps(f, root, lit)
	}

	return root.String()
}

func (a *analysis) addProps(f fnScope, root *propEntry, lit *ast.CompositeLit) {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.BasicLit)
		if !ok || key.Kind != token.STRING {
			continue
		}
		name, err := strconv.Unquote(key.Value)
		if err != nil {
			continue
		}
		ts, optional := a.value(f, kv.Value)
		root.set(name, ts, optional)
	}
}

// propsLiteral returns the props literal an expression is or names.
func (a *analysis) propsLiteral(f fnScope, expr ast.Expr) (*ast.CompositeLit, bool) {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		return e, a.isProps(f.s, e.Type)
	case *ast.Ident:
		var found *ast.CompositeLit
		if f.body == nil {
			return nil, false
		}
		ast.Inspect(f.body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || found != nil || len(assign.Lhs) != len(assign.Rhs) {
				return found == nil
			}
			for i, lhs := range assign.Lhs {
				if lit, ok := assign.Rhs[i].(*ast.CompositeLit); ok && isIdent(lhs, e.Name) && a.isProps(f.s, lit.Type) {
					found = lit
				}
			}

			return found == nil
		})

		return found, found != nil
	}

	return nil, false
}

// forward is a function that renders the component its caller names.
type forward struct {
	path, name string
	param      int
	props      string
	see        string
}

// pages returns the Inertia pages fn renders, and the components it renders
// for its callers.
func (a *analysis) pages(f fnScope, fn *ast.FuncDecl, see string) ([]Page, []forward) {
	inertiaName := importName(f.s.file, inertiaPackage)
	if inertiaName == "" {
		return nil, nil
	}
	var pages []Page
	var forwards []forward
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !isIdent(sel.X, inertiaName) {
			return true
		}
		switch sel.Sel.Name {
		case "Render":
			props := a.renderProps(f, call.Args[1:])
			if component, ok := stringArg(call, 0); ok {
				pages = append(pages, Page{Component: component, Props: props, See: see})
			} else if i := paramIndex(fn, call.Args[0]); i >= 0 && fn.Recv == nil {
				forwards = append(forwards, forward{path: f.s.path, name: fn.Name.Name, param: i, props: props, see: see})
			}
		case "RenderPage":
			t, ok := a.goType(f, call.Args[0], 0)
			if !ok || t.expr == nil {
				return true
			}
			if q, path, name := a.m.named(t.s.p, t.s.path, t.s.file, t.expr); q != nil {
				if component := returnedString(q, name, "Component"); component != "" {
					pages = append(pages, Page{Component: component, Props: a.declare(t.s, q, path, name), See: see})
				}
			}
		}

		return true
	})

	return pages, forwards
}

// renderProps returns the type of inertia.Render's props arguments.
func (a *analysis) renderProps(f fnScope, args []ast.Expr) string {
	var lits []*ast.CompositeLit
	unknown := false
	for _, arg := range args {
		if isIdent(arg, "nil") {
			continue
		}
		if lit, ok := a.propsLiteral(f, arg); ok {
			lits = append(lits, lit)
		} else {
			unknown = true
		}
	}
	props := ""
	if len(lits) > 0 {
		props = a.propsType(f, lits)
	}
	if unknown {
		props = strings.TrimPrefix(cmp.Or(props, "{}")+" & Record<string, unknown>", "{} & ")
	}

	return props
}

func paramIndex(fn *ast.FuncDecl, expr ast.Expr) int {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return -1
	}
	i := 0
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			if name.Name == ident.Name {
				return i
			}
			i++
		}
	}

	return -1
}

// forwarded returns the pages callers of forwarding functions render.
func (a *analysis) forwarded(forwards []forward) []Page {
	if len(forwards) == 0 {
		return nil
	}
	var pages []Page
	for _, path := range a.m.packagePaths(a.options.AppPaths) {
		p := a.m.load(path)
		if p == nil {
			continue
		}
		for _, file := range p.files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				see := path + "." + qualifiedName(fn)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					calledPath, name := path, ""
					switch fun := call.Fun.(type) {
					case *ast.Ident:
						name = fun.Name
					case *ast.SelectorExpr:
						if ident, ok := fun.X.(*ast.Ident); ok {
							calledPath, name = importPathOf(file, ident.Name), fun.Sel.Name
						}
					}
					for _, fw := range forwards {
						if fw.path != calledPath || fw.name != name {
							continue
						}
						if component, ok := stringArg(call, fw.param); ok {
							pages = append(pages, Page{Component: component, Props: fw.props, See: see})
						}
					}

					return true
				})
			}
		}
	}

	return pages
}

// returnedString returns the string literal a type's method returns.
func returnedString(p *pkg, typeName, method string) string {
	ref, ok := p.funcs[funcKey(typeName, method)]
	if !ok || len(ref.decl.Body.List) != 1 {
		return ""
	}
	ret, ok := ref.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return ""
	}
	if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if value, err := strconv.Unquote(lit.Value); err == nil {
			return value
		}
	}

	return ""
}

// share is a place that shares props with every page: a Share function's
// literal, or one inertia.Share call.
type share struct {
	f         fnScope
	lits      []*ast.CompositeLit
	key       string
	value     ast.Expr
	allErrors bool
	unknown   bool
}

// shares returns the props body shares with every page.
func (a *analysis) shares(f fnScope, body ast.Node) []share {
	inertiaName := importName(f.s.file, inertiaPackage)
	if inertiaName == "" {
		return nil
	}
	var out []share
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			sel, ok := node.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Middleware" || !isIdent(sel.X, inertiaName) {
				return true
			}
			found := share{f: f}
			shares := false
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch {
				case isIdent(kv.Key, "Share"):
					shares = !isIdent(kv.Value, "nil")
					found.f, found.lits = a.shareFunc(f, kv.Value)
				case isIdent(kv.Key, "AllErrors"):
					found.allErrors = isIdent(kv.Value, "true")
				}
			}
			// A Share function the source doesn't show shares some props.
			found.unknown = shares && found.lits == nil
			if shares || found.allErrors {
				out = append(out, found)
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Share" || !isIdent(sel.X, inertiaName) || len(node.Args) != 3 {
				return true
			}
			if key, ok := stringArg(node, 1); ok {
				out = append(out, share{f: f, key: key, value: node.Args[2]})
			}
		}

		return true
	})

	return out
}

// shareFunc returns the props literal a Share function returns.
func (a *analysis) shareFunc(f fnScope, expr ast.Expr) (fnScope, []*ast.CompositeLit) {
	var target fnScope
	switch e := expr.(type) {
	case *ast.FuncLit:
		target = fnScope{s: f.s, typ: e.Type, body: e.Body}
	case *ast.Ident:
		ref, ok := f.s.p.funcs[funcKey("", e.Name)]
		if !ok {
			return f, nil
		}
		target = fnScope{s: scope{p: f.s.p, path: f.s.path, file: f.s.p.files[ref.file]}, typ: ref.decl.Type, body: ref.decl.Body}
	case *ast.SelectorExpr:
		ident, ok := e.X.(*ast.Ident)
		if !ok {
			return f, nil
		}
		path := importPathOf(f.s.file, ident.Name)
		q := a.m.load(path)
		if q == nil {
			return f, nil
		}
		ref, ok := q.funcs[funcKey("", e.Sel.Name)]
		if !ok {
			return f, nil
		}
		target = fnScope{s: scope{p: q, path: path, file: q.files[ref.file]}, typ: ref.decl.Type, body: ref.decl.Body}
	default:
		return f, nil
	}

	var lits []*ast.CompositeLit
	ast.Inspect(target.body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok || lits != nil {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
			if lit, ok := a.propsLiteral(target, ret.Results[0]); ok {
				lits = []*ast.CompositeLit{lit}
			}
		}

		return true
	})

	return target, lits
}

func (a *analysis) sharedProps(shares []share) (string, bool) {
	if len(shares) == 0 {
		return "", false
	}
	root := &propEntry{}
	allErrors, unknown := false, false
	for _, sh := range shares {
		allErrors = allErrors || sh.allErrors
		unknown = unknown || sh.unknown
		for _, lit := range sh.lits {
			a.addProps(sh.f, root, lit)
		}
	}
	for _, sh := range shares {
		if sh.key != "" {
			ts, _ := a.value(sh.f, sh.value)
			root.set(sh.key, ts, true)
		}
	}

	shared := root.String()
	switch {
	case unknown && len(root.children) == 0:
		shared = "Record<string, unknown>"
	case unknown:
		shared += " & Record<string, unknown>"
	}

	return shared, allErrors
}

// channels returns the broadcast channels fn authorizes on a
// *routing.Channels parameter.
func channels(file *ast.File, fn *ast.FuncDecl) []string {
	routingName := importName(file, routingPackage)
	if routingName == "" {
		return nil
	}
	var out []string
	ast.Inspect(fn, func(n ast.Node) bool {
		var typ *ast.FuncType
		var body *ast.BlockStmt
		switch node := n.(type) {
		case *ast.FuncDecl:
			typ, body = node.Type, node.Body
		case *ast.FuncLit:
			typ, body = node.Type, node.Body
		default:
			return true
		}
		var names []string
		for _, field := range typ.Params.List {
			star, ok := field.Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Channels" && isIdent(sel.X, routingName) {
				for _, name := range field.Names {
					names = append(names, name.Name)
				}
			}
		}
		if len(names) == 0 || body == nil {
			return true
		}
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Private" && sel.Sel.Name != "Presence" {
				return true
			}
			if ident, ok := sel.X.(*ast.Ident); ok && slices.Contains(names, ident.Name) {
				if name, ok := stringArg(call, 0); ok {
					out = append(out, name)
				}
			}

			return true
		})

		return false
	})

	return out
}

// event returns the broadcast event whose BroadcastOn method fn is.
func (a *analysis) event(s scope, fn *ast.FuncDecl) (Event, bool) {
	if fn.Recv == nil || fn.Name.Name != "BroadcastOn" {
		return Event{}, false
	}
	name := receiverName(fn)
	spec, file := s.p.typeSpec(name)
	if spec == nil || spec.TypeParams != nil || hasDirective(s.p.typeDoc(name), ignoreDirective) {
		return Event{}, false
	}
	event := Event{
		Name: cmp.Or(returnedString(s.p, name, "BroadcastAs"), name),
		See:  s.path + "." + name,
		Path: s.p.names[slices.Index(s.p.files, file)],
		Line: a.m.fset.Position(spec.Pos()).Line,
	}
	if ref, ok := s.p.funcs[funcKey(name, "BroadcastWith")]; ok {
		f := fnScope{s: scope{p: s.p, path: s.path, file: s.p.files[ref.file]}, typ: ref.decl.Type, body: ref.decl.Body, recv: ref.decl.Recv}
		ast.Inspect(ref.decl.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok || event.Payload != "" {
				return false
			}
			if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				event.Payload, _ = a.value(f, ret.Results[0])
			}

			return true
		})
	} else {
		event.Payload = a.declare(s, s.p, s.path, name)
	}

	return event, true
}

// paginatorOf returns the JSON type of a paginator of element.
func paginatorOf(kind, element string) string {
	data := "data: " + group(element) + "[]"
	switch kind {
	case "SimplePaginator":
		return paginator("current_page: number", "current_page_url: string", data, "first_page_url: string",
			"from: number | null", "next_page_url: string | null", "path: string", "per_page: number",
			"prev_page_url: string | null", "to: number | null")
	case "CursorPaginator":
		return paginator(data, "path: string", "per_page: number", "next_cursor: string | null",
			"next_page_url: string | null", "prev_cursor: string | null", "prev_page_url: string | null")
	}

	return paginator("current_page: number", data, "first_page_url: string", "from: number | null",
		"last_page: number", "last_page_url: string", "links: PaginationLink[]", "next_page_url: string | null",
		"path: string", "per_page: number", "prev_page_url: string | null", "to: number | null", "total: number")
}
