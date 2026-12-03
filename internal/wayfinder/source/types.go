package source

import (
	"fmt"
	"go/ast"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Decl is one of the application's types, which types.d.ts declares in
// the namespace of the Go package that declares it.
type Decl struct {
	ImportPath string
	// Name is the type's name in TypeScript, which //wayfinder:rename
	// changes.
	Name string
	// Doc is the type's doc comment, without directives.
	Doc []string
	// Type is the TypeScript type. It refers to other declarations with
	// [Ref] markers.
	Type string
	// Enum lists an enum's constants, whose union Type is.
	Enum []Constant
	// See is the type's qualified Go name, and Path and Line its source.
	See  string
	Path string
	Line int
}

// Constant is one of an enum's values, as a TypeScript literal.
type Constant struct{ Name, Value string }

// Ref returns the marker a declaration's text refers to another by.
func Ref(importPath, name string) string {
	return "\x00" + importPath + "\x01" + name + "\x00"
}

// refPattern matches a [Ref] marker.
var refPattern = regexp.MustCompile("\x00([^\x00\x01]*)\x01([^\x00]*)\x00")

// Refs calls fn for each marker in text and replaces it with fn's result.
func Refs(text string, fn func(importPath, name string) string) string {
	return refPattern.ReplaceAllStringFunc(text, func(marker string) string {
		match := refPattern.FindStringSubmatch(marker)

		return fn(match[1], match[2])
	})
}

const (
	frameworkPath   = "go.laravel.com"
	inertiaPackage  = frameworkPath + "/inertia"
	routingPackage  = frameworkPath + "/routing"
	validationPkg   = frameworkPath + "/validation"
	rulePackage     = validationPkg + "/rule"
	webPackage      = frameworkPath + "/web"
	ignoreDirective = "//wayfinder:ignore"
	typeDirective   = "//wayfinder:type"
	renameDirective = "//wayfinder:rename "
)

type typeKey struct{ path, name string }

// declState is one declaration while the types are collected.
type declState struct {
	Decl
	key  typeKey
	done bool
}

// scope is where a type expression is read: the package and file that
// declare it, which direction its JSON goes, and its type parameters.
type scope struct {
	p      *pkg
	path   string
	file   *ast.File
	input  bool
	params map[string]string
	depth  int
}

func (s scope) deeper() scope {
	s.depth++

	return s
}

// declare returns a marker for the named type, declaring it first.
func (a *analysis) declare(s scope, p *pkg, path, name string) string {
	key := typeKey{path, name}
	if state, ok := a.decls[key]; ok {
		return Ref(state.ImportPath, state.Name)
	}
	spec, file := p.typeSpec(name)
	doc := p.typeDoc(name)
	if spec == nil || hasDirective(doc, ignoreDirective) {
		return "unknown"
	}
	if a.hasMethod(p, name, "MarshalJSON", "MarshalJSONTo") {
		return "unknown"
	}
	if a.hasMethod(p, name, "MarshalText") {
		return "string"
	}

	_, isEnum := enum(p, spec)
	if s.input && !isEnum {
		// Input is written inline, as PHP writes a form request's rules,
		// so a type a handler both receives and sends keeps one shape.
		return a.expand(key, func() string {
			inner := scope{p: p, path: path, file: file, input: true, depth: s.depth + 1}
			if st, ok := spec.Type.(*ast.StructType); ok {
				return a.object(inner, st, a.required(p, name, st))
			}

			return a.typeScript(inner, spec.Type)
		})
	}

	tsName := name
	if rename := directiveValue(doc, renameDirective); rename != "" {
		if !identifier.MatchString(rename) {
			a.errs = append(a.errs, fmt.Errorf("%s.%s: %s needs a TypeScript identifier, not %q", path, name, strings.TrimSpace(renameDirective), rename))
		} else {
			tsName = rename
		}
	}
	state := &declState{Decl: Decl{
		ImportPath: path,
		Name:       tsName,
		Doc:        docLines(doc),
		See:        path + "." + name,
		Path:       p.names[slices.Index(p.files, file)],
		Line:       a.m.fset.Position(spec.Pos()).Line,
	}, key: key}
	a.decls[key] = state
	a.order = append(a.order, key)

	inner := scope{p: p, path: path, file: file}
	if values, ok := enum(p, spec); ok {
		state.Enum = values
		var literals []string
		for _, v := range values {
			if !slices.Contains(literals, v.Value) {
				literals = append(literals, v.Value)
			}
		}
		state.Type = strings.Join(literals, " | ")
	} else if st, ok := spec.Type.(*ast.StructType); ok {
		state.Type = a.object(inner, st, nil)
	} else {
		state.Type = a.typeScript(inner, spec.Type)
	}
	state.done = true

	return Ref(path, tsName)
}

// typeScript returns the TypeScript type of the JSON a Go type encodes as.
func (a *analysis) typeScript(s scope, expr ast.Expr) string {
	if s.depth > maxDepth {
		return "unknown"
	}
	switch t := expr.(type) {
	case *ast.ParenExpr:
		return a.typeScript(s, t.X)
	case *ast.StarExpr:
		return a.typeScript(s.deeper(), t.X) + " | null"
	case *ast.Ident:
		if ts, ok := s.params[t.Name]; ok {
			return ts
		}
		if ts, ok := builtin(t.Name); ok {
			return ts
		}
		if spec, _ := s.p.typeSpec(t.Name); spec != nil {
			return a.named(s, s.p, s.path, t.Name, nil)
		}

		return "unknown"
	case *ast.ArrayType:
		if isIdent(t.Elt, "byte") || isIdent(t.Elt, "uint8") {
			return "string"
		}

		return group(a.typeScript(s.deeper(), t.Elt)) + "[]"
	case *ast.MapType:
		return "Record<string, " + a.typeScript(s.deeper(), t.Value) + ">"
	case *ast.StructType:
		return a.object(s, t, nil)
	case *ast.SelectorExpr:
		return a.selector(s, t, nil)
	case *ast.IndexExpr:
		return a.instance(s, t.X, []ast.Expr{t.Index})
	case *ast.IndexListExpr:
		return a.instance(s, t.X, t.Indices)
	}

	return "unknown"
}

func builtin(name string) (string, bool) {
	switch name {
	case "bool":
		return "boolean", true
	case "string":
		return "string", true
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"float32", "float64", "byte", "rune":
		return "number", true
	case "any", "error":
		return "unknown", true
	}

	return "", false
}

// group parenthesizes a union or intersection before [].
func group(ts string) string {
	if strings.Contains(ts, " | ") || strings.Contains(ts, " & ") {
		return "(" + ts + ")"
	}

	return ts
}

// instance returns the type of a generic type's instantiation, which is
// written inline since TypeScript can't name each instantiation.
func (a *analysis) instance(s scope, generic ast.Expr, args []ast.Expr) string {
	switch g := generic.(type) {
	case *ast.SelectorExpr:
		return a.selector(s, g, args)
	case *ast.Ident:
		if spec, _ := s.p.typeSpec(g.Name); spec != nil {
			return a.named(s, s.p, s.path, g.Name, args)
		}
	}

	return "unknown"
}

// selector returns the type of pkg.Name, resolving the module's own
// packages and the framework and standard library types the JSON knows.
func (a *analysis) selector(s scope, sel *ast.SelectorExpr, args []ast.Expr) string {
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return "unknown"
	}
	path := importPathOf(s.file, ident.Name)
	if q := a.m.load(path); q != nil {
		if spec, _ := q.typeSpec(sel.Sel.Name); spec != nil {
			return a.named(s, q, path, sel.Sel.Name, args)
		}

		return "unknown"
	}

	arg := func(i int) string {
		if i < len(args) {
			return a.typeScript(s.deeper(), args[i])
		}

		return "unknown"
	}
	switch path + "." + sel.Sel.Name {
	case "time.Time", "go.laravel.com/date.Date", "go.laravel.com/numeric.Decimal", "uuid.UUID", "github.com/google/uuid.UUID",
		"net/netip.Addr", "net/netip.Prefix", "net/netip.AddrPort":
		return "string"
	case "go.laravel.com/db.JSON", validationPkg + ".Sometimes":
		return arg(0)
	case webPackage + ".Upload":
		return "File"
	case "database/sql.NullString":
		return "{ String: string, Valid: boolean }"
	case "database/sql.NullInt64", "database/sql.NullInt32", "database/sql.NullInt16", "database/sql.NullByte", "database/sql.NullFloat64":
		field := strings.TrimPrefix(sel.Sel.Name, "Null")

		return "{ " + field + ": number, Valid: boolean }"
	case "database/sql.NullBool":
		return "{ Bool: boolean, Valid: boolean }"
	case "database/sql.NullTime":
		return "{ Time: string, Valid: boolean }"
	case "database/sql.Null":
		return "{ V: " + arg(0) + ", Valid: boolean }"
	case "go.laravel.com/pagination.Paginator":
		return paginator("current_page: number", "data: "+group(arg(0))+"[]", "first_page_url: string",
			"from: number | null", "last_page: number", "last_page_url: string", "links: PaginationLink[]",
			"next_page_url: string | null", "path: string", "per_page: number", "prev_page_url: string | null",
			"to: number | null", "total: number")
	case "go.laravel.com/pagination.SimplePaginator":
		return paginator("current_page: number", "current_page_url: string", "data: "+group(arg(0))+"[]",
			"first_page_url: string", "from: number | null", "next_page_url: string | null", "path: string",
			"per_page: number", "prev_page_url: string | null", "to: number | null")
	case "go.laravel.com/pagination.CursorPaginator":
		return paginator("data: "+group(arg(0))+"[]", "path: string", "per_page: number",
			"next_cursor: string | null", "next_page_url: string | null", "prev_cursor: string | null",
			"prev_page_url: string | null")
	}

	return "unknown"
}

// paginationLink is a link of a length-aware paginator's links.
const paginationLink = "{ url: string | null, label: string, page?: number | null, active: boolean }"

func paginator(fields ...string) string {
	return "{ " + strings.Replace(strings.Join(fields, ", "), "PaginationLink", paginationLink, 1) + " }"
}

// named returns the type of a type the module declares: a reference to its
// declaration, or the instantiation of a generic type inline.
func (a *analysis) named(s scope, p *pkg, path, name string, args []ast.Expr) string {
	spec, file := p.typeSpec(name)
	if spec.Assign.IsValid() && spec.TypeParams == nil {
		return a.typeScript(scope{p: p, path: path, file: file, input: s.input, depth: s.depth + 1}, spec.Type)
	}
	if spec.TypeParams == nil {
		return a.declare(s, p, path, name)
	}
	if hasDirective(p.typeDoc(name), ignoreDirective) {
		return "unknown"
	}
	params := a.typeParams(s, spec, args)

	return a.expand(typeKey{path, name}, func() string {
		return a.typeScript(scope{p: p, path: path, file: file, input: s.input, params: params, depth: s.depth + 1}, spec.Type)
	})
}

// typeParams maps a generic type's parameters to the types of args.
func (a *analysis) typeParams(s scope, spec *ast.TypeSpec, args []ast.Expr) map[string]string {
	params := map[string]string{}
	if spec.TypeParams == nil {
		return params
	}
	i := 0
	for _, field := range spec.TypeParams.List {
		for _, ident := range field.Names {
			params[ident.Name] = "unknown"
			if i < len(args) {
				params[ident.Name] = a.typeScript(s.deeper(), args[i])
			}
			i++
		}
	}

	return params
}

// expand writes a type inline, or unknown where it refers to itself, so
// a recursive type is written once rather than to maxDepth.
func (a *analysis) expand(key typeKey, write func() string) string {
	if a.expanding[key] {
		return "unknown"
	}
	a.expanding[key] = true
	defer delete(a.expanding, key)

	return write()
}

// field is one property of an object type.
type field struct {
	name, ts string
	optional bool
	tagged   bool
	depth    int
}

// object returns the type of a struct's JSON, as encoding/json/v2 writes it.
// required lists an input's required fields.
func (a *analysis) object(s scope, st *ast.StructType, required map[string]bool) string {
	fields := a.fields(s, st, 0, false, required)

	// A field from an embedded struct loses to one nearer the top, as Go's
	// promotion rules decide.
	nearest := map[string]int{}
	for _, f := range fields {
		if d, ok := nearest[f.name]; !ok || f.depth < d {
			nearest[f.name] = f.depth
		}
	}
	// Of several fields at that depth, encoding/json/v2 keeps the one
	// tagged with the name, or drops them all.
	winner := map[string]int{}
	for i, f := range fields {
		if f.depth != nearest[f.name] {
			continue
		}
		j, ok := winner[f.name]
		switch {
		case !ok:
			winner[f.name] = i
		case j >= 0 && fields[j].tagged == f.tagged, j < 0 && !f.tagged:
			winner[f.name] = -1
		case f.tagged && (j < 0 || !fields[j].tagged):
			winner[f.name] = i
		}
	}
	var properties []string
	for i, f := range fields {
		if winner[f.name] == i {
			properties = append(properties, property(f.name, f.ts, f.optional))
		}
	}

	return objectType(properties)
}

// property writes an object type's property as PHP Wayfinder does.
func property(name, ts string, optional bool) string {
	if optional {
		return propertyKey(name) + "?: " + ts
	}

	return propertyKey(name) + ": " + ts
}

func objectType(properties []string) string {
	if len(properties) == 0 {
		return "Record<string, never>"
	}

	return "{ " + strings.Join(properties, ", ") + " }"
}

func (a *analysis) fields(s scope, st *ast.StructType, depth int, optional bool, required map[string]bool) []field {
	if depth > maxDepth {
		return nil
	}
	var out []field
	for _, f := range st.Fields.List {
		if hasDirective(docText(f.Doc), ignoreDirective) || hasDirective(docText(f.Comment), ignoreDirective) {
			continue
		}
		name, options := jsonTag(f)
		if name == "-" && !slices.Contains(options, "") {
			continue
		}

		if len(f.Names) == 0 {
			embedded := embeddedName(f.Type)
			_, pointer := f.Type.(*ast.StarExpr)
			if name == "" || slices.Contains(options, "inline") {
				if inner, innerScope, key, ok := a.structOf(s, f.Type); ok {
					if !a.expanding[key] {
						a.expanding[key] = true
						out = append(out, a.fields(innerScope, inner, depth+1, optional || pointer, required)...)
						delete(a.expanding, key)
					}

					continue
				}
			}
			if !embedded.IsExported() {
				continue
			}
			out = append(out, a.property(s, f, embedded.Name, name, options, depth, optional, required))

			continue
		}
		for _, ident := range f.Names {
			if !ident.IsExported() {
				continue
			}
			out = append(out, a.property(s, f, ident.Name, name, options, depth, optional, required))
		}
	}

	return out
}

func (a *analysis) property(s scope, f *ast.Field, goName, jsonName string, options []string, depth int, optional bool, required map[string]bool) field {
	name := goName
	if jsonName != "" {
		name = jsonName
	}
	ts := a.typeScript(s.deeper(), f.Type)
	omits := slices.Contains(options, "omitzero") || slices.Contains(options, "omitempty")
	if _, pointer := f.Type.(*ast.StarExpr); pointer && omits && !s.input {
		ts = strings.TrimSuffix(ts, " | null")
	}
	if slices.Contains(options, "string") && (ts == "number" || ts == "boolean") {
		ts = "string"
	}
	if s.input {
		optional = optional || !required[name]
	} else {
		_, relation := tagOf(f).Lookup("model")
		optional = optional || omits || relation
	}
	if a.isSometimes(s, f.Type) {
		optional = true
	}

	return field{name: name, ts: ts, optional: optional, tagged: jsonName != "", depth: depth}
}

// structOf returns the struct an embedded field names, if the module
// declares it, with a generic struct's type arguments in its scope.
func (a *analysis) structOf(s scope, expr ast.Expr) (*ast.StructType, scope, typeKey, bool) {
	expr = deref(expr)
	var args []ast.Expr
	switch g := expr.(type) {
	case *ast.IndexExpr:
		expr, args = g.X, []ast.Expr{g.Index}
	case *ast.IndexListExpr:
		expr, args = g.X, g.Indices
	}
	q, path, name := a.m.named(s.p, s.path, s.file, expr)
	if q == nil {
		return nil, s, typeKey{}, false
	}
	spec, file := q.typeSpec(name)
	st, ok := spec.Type.(*ast.StructType)

	return st, scope{p: q, path: path, file: file, input: s.input, params: a.typeParams(s, spec, args), depth: s.depth + 1}, typeKey{path, name}, ok
}

func (a *analysis) isSometimes(s scope, expr ast.Expr) bool {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return false
	}
	sel, ok := index.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Sometimes" {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)

	return ok && importPathOf(s.file, ident.Name) == validationPkg
}

func tagOf(f *ast.Field) reflect.StructTag {
	if f.Tag == nil {
		return ""
	}
	tag, err := strconv.Unquote(f.Tag.Value)
	if err != nil {
		return ""
	}

	return reflect.StructTag(tag)
}

// jsonTag returns a field's JSON name and options. A quoted name, which v2
// allows, is unquoted.
func jsonTag(f *ast.Field) (string, []string) {
	tag, ok := tagOf(f).Lookup("json")
	if !ok {
		return "", nil
	}
	name, rest, _ := strings.Cut(tag, ",")
	if strings.HasPrefix(name, "'") && strings.HasSuffix(name, "'") && len(name) > 1 {
		name = name[1 : len(name)-1]
	}
	var options []string
	if rest != "" {
		options = strings.Split(rest, ",")
	}

	return name, options
}

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func propertyKey(name string) string {
	if identifier.MatchString(name) {
		return name
	}

	return jsonString(name)
}

// jsonString quotes s as a JSON string, which is also a JavaScript string.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r < 0x20 || r == '\u2028' || r == '\u2029':
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')

	return b.String()
}

// enum returns a named basic type's constants, when it has some.
func enum(p *pkg, spec *ast.TypeSpec) ([]Constant, bool) {
	ident, ok := spec.Type.(*ast.Ident)
	if !ok || spec.TypeParams != nil {
		return nil, false
	}
	underlying, ok := builtin(ident.Name)
	if !ok || underlying == "unknown" || underlying == "boolean" {
		return nil, false
	}
	values, ok := constants(p, spec.Name.Name)

	return values, ok && len(values) > 0
}

// constants returns the constants of type name in declaration order, with
// their values as TypeScript literals.
func constants(p *pkg, name string) ([]Constant, bool) {
	var out []Constant
	for _, file := range p.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			var typ ast.Expr
			var values []ast.Expr
			for iota, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				if vs.Type != nil || len(vs.Values) > 0 {
					typ, values = vs.Type, vs.Values
				}
				if !isIdent(typ, name) {
					continue
				}
				if hasDirective(docText(vs.Doc), ignoreDirective) || hasDirective(docText(vs.Comment), ignoreDirective) {
					continue
				}
				for i, ident := range vs.Names {
					if ident.Name == "_" || i >= len(values) {
						continue
					}
					value, ok := literal(values[i], int64(iota))
					if !ok {
						return nil, false
					}
					if ident.IsExported() {
						out = append(out, Constant{Name: ident.Name, Value: value})
					}
				}
			}
		}
	}

	return out, true
}

// literal evaluates a constant expression of strings, numbers, and iota.
func literal(expr ast.Expr, iota int64) (string, bool) {
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		return literal(call.Args[0], iota)
	}
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		value, err := strconv.Unquote(lit.Value)

		return jsonString(value), err == nil
	}
	n, ok := evalInt(expr, iota)

	return strconv.FormatInt(n, 10), ok
}

func evalInt(expr ast.Expr, iota int64) (int64, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return evalInt(e.X, iota)
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.ReplaceAll(e.Value, "_", ""), 0, 64)

		return n, err == nil
	case *ast.Ident:
		return iota, e.Name == "iota"
	case *ast.UnaryExpr:
		n, ok := evalInt(e.X, iota)
		if e.Op == token.SUB {
			return -n, ok
		}

		return n, ok && e.Op == token.ADD
	case *ast.BinaryExpr:
		x, okX := evalInt(e.X, iota)
		y, okY := evalInt(e.Y, iota)
		if !okX || !okY {
			return 0, false
		}
		switch e.Op {
		case token.ADD:
			return x + y, true
		case token.SUB:
			return x - y, true
		case token.MUL:
			return x * y, true
		case token.SHL:
			return x << y, y >= 0 && y < 63
		}
	}

	return 0, false
}

func (a *analysis) hasMethod(p *pkg, typeName string, names ...string) bool {
	for _, name := range names {
		if _, ok := p.funcs[funcKey(typeName, name)]; ok {
			return true
		}
	}

	return false
}

// docText returns a comment group's lines, without their comment markers,
// keeping directives such as //wayfinder:ignore whole.
func docText(group *ast.CommentGroup) string {
	if group == nil {
		return ""
	}
	var lines []string
	for _, c := range group.List {
		lines = append(lines, c.Text)
	}

	return strings.Join(lines, "\n")
}

func hasDirective(doc, directive string) bool {
	for line := range strings.Lines(doc) {
		if strings.TrimSpace(line) == directive {
			return true
		}
	}

	return false
}

func directiveValue(doc, directive string) string {
	for line := range strings.Lines(doc) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), directive); ok {
			return strings.TrimSpace(value)
		}
	}

	return ""
}

// docLines returns a Go doc comment's lines, leaving out directives.
func docLines(doc string) []string {
	var lines []string
	for line := range strings.Lines(doc) {
		line = strings.TrimRight(line, "\n")
		if strings.HasPrefix(line, "/*") {
			line = strings.TrimSuffix(strings.TrimPrefix(line, "/*"), "*/")
		} else {
			line = strings.TrimPrefix(line, "//")
			if line != "" && line[0] != ' ' && line[0] != '\t' {
				continue // a directive, such as //wayfinder:ignore or //go:generate
			}
		}
		lines = append(lines, strings.ReplaceAll(strings.TrimRight(strings.TrimPrefix(line, " "), " \t"), "*/", "*\\/"))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	return lines
}
