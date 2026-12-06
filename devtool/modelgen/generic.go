package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/types"
)

// genericStruct instantiates a generic struct's field types without compiling
// or executing the application.
func (pkg *sourcePackage) genericStruct(base ast.Expr, args []ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) (*ast.StructType, *ast.File, *sourcePackage, error) {
	owner, name, err := pkg.genericOwner(base, file)
	if err != nil {
		return nil, nil, nil, err
	}
	spec, source := owner.findType(name)
	if spec == nil || spec.TypeParams == nil {
		return nil, nil, nil, fmt.Errorf("%s: cannot find generic type %s", pkg.fset.Position(base.Pos()), name)
	}
	if sources != nil {
		sources[source] = true
	}
	key := owner.path + ":" + name
	if seen[key] {
		return nil, nil, nil, fmt.Errorf("%s: recursive generic type %s", pkg.fset.Position(base.Pos()), name)
	}
	seen[key] = true
	defer delete(seen, key)
	bindings, err := pkg.typeBindings(spec, args, base, file, owner, source)
	if err != nil {
		return nil, nil, nil, err
	}
	resolved, err := pkg.instantiateType(spec.Type, bindings)
	if err != nil {
		return nil, nil, nil, err
	}

	return owner.structType(resolved, source, seen, sources)
}

func (pkg *sourcePackage) genericOwner(base ast.Expr, file *ast.File) (*sourcePackage, string, error) {
	switch t := base.(type) {
	case *ast.Ident:
		return pkg, t.Name, nil
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			return nil, "", fmt.Errorf("%s: unsupported generic type", pkg.fset.Position(base.Pos()))
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "" {
			return nil, "", fmt.Errorf("%s: cannot resolve import %s", pkg.fset.Position(id.Pos()), id.Name)
		}
		owner, err := pkg.importPackage(path)
		if err != nil {
			return nil, "", err
		}

		return owner, t.Sel.Name, nil
	default:
		return nil, "", fmt.Errorf("%s: unsupported generic type", pkg.fset.Position(base.Pos()))
	}
}

func (pkg *sourcePackage) typeBindings(spec *ast.TypeSpec, args []ast.Expr, base ast.Expr, file *ast.File, owner *sourcePackage, source *ast.File) (map[string]ast.Expr, error) {
	bindings := map[string]ast.Expr{}
	i := 0
	for _, parameter := range spec.TypeParams.List {
		for _, ident := range parameter.Names {
			if i >= len(args) {
				return nil, fmt.Errorf("%s: wrong number of type arguments", pkg.fset.Position(base.Pos()))
			}
			arg, err := pkg.bindArgument(args[i], file, owner, source)
			if err != nil {
				return nil, err
			}
			bindings[ident.Name] = arg
			i++
		}
	}
	if i != len(args) {
		return nil, fmt.Errorf("%s: wrong number of type arguments", pkg.fset.Position(base.Pos()))
	}

	return bindings, nil
}

func (pkg *sourcePackage) bindArgument(arg ast.Expr, file *ast.File, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	if owner == pkg && source == file {
		return arg, nil
	}
	var text bytes.Buffer
	if err := format.Node(&text, pkg.fset, arg); err != nil {
		return nil, err
	}
	parsed, err := parser.ParseExpr(text.String())
	if err != nil {
		return nil, err
	}

	return pkg.rebindArgument(parsed, file, owner, source)
}

func (pkg *sourcePackage) instantiateType(typ ast.Expr, bindings map[string]ast.Expr) (ast.Expr, error) {
	var b bytes.Buffer
	if err := format.Node(&b, pkg.fset, typ); err != nil {
		return nil, err
	}
	clone, err := parser.ParseExprFrom(pkg.fset, pkg.fset.Position(typ.Pos()).Filename+"#modelgen", b.Bytes(), 0)
	if err != nil {
		return nil, err
	}

	return substituteType(clone, bindings)
}

const localTypeMarker = "__modelgen_local"

// genericScalar follows instantiated scalar types and generic aliases.
func (pkg *sourcePackage) genericScalar(base ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) string {
	owner := pkg
	var name string
	switch t := base.(type) {
	case *ast.Ident:
		name = t.Name
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			return ""
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "" {
			return ""
		}
		var err error
		owner, err = pkg.importPackage(path)
		if err != nil {
			return ""
		}
		name = t.Sel.Name
	default:
		return ""
	}
	spec, source := owner.findType(name)
	if spec == nil || spec.TypeParams == nil {
		return ""
	}
	parameters := map[string]bool{}
	for _, field := range spec.TypeParams.List {
		for _, id := range field.Names {
			parameters[id.Name] = true
		}
	}
	// Go doesn't allow a declaration whose entire right-hand side is its
	// own type parameter. Avoid resolving such invalid source as a package type.
	if id, ok := spec.Type.(*ast.Ident); ok && parameters[id.Name] {
		return ""
	}
	if sources != nil {
		sources[source] = true
	}
	key := owner.path + ":" + name
	if seen[key] {
		return ""
	}
	seen[key] = true
	return owner.scalarField(spec.Type, source, seen, sources)
}

func (pkg *sourcePackage) argumentImport(owner *sourcePackage, file *ast.File, path string) string {
	imports := owner.sourceImports(file)
	for i := 1; ; i++ {
		name := fmt.Sprintf("modelgenarg%d", i)
		if imports[name] == "" || imports[name] == path {
			imports[name] = path
			return name
		}
	}
}

func (pkg *sourcePackage) rebindArgument(expr ast.Expr, file *ast.File, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	switch t := expr.(type) {
	case *ast.Ident:
		return pkg.rebindIdent(t, owner, source)
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("unsupported generic type argument")
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "" {
			return nil, fmt.Errorf("cannot resolve import %s in generic type argument", id.Name)
		}
		t.X = ast.NewIdent(pkg.argumentImport(owner, source, path))
		return t, nil
	case *ast.StarExpr:
		var err error
		t.X, err = pkg.rebindArgument(t.X, file, owner, source)
		return t, err
	case *ast.Ellipsis:
		var err error
		t.Elt, err = pkg.rebindArgument(t.Elt, file, owner, source)
		return t, err
	case *ast.ChanType:
		var err error
		t.Value, err = pkg.rebindArgument(t.Value, file, owner, source)
		return t, err
	case *ast.FuncType:
		for _, list := range []*ast.FieldList{t.Params, t.Results} {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				var err error
				field.Type, err = pkg.rebindArgument(field.Type, file, owner, source)
				if err != nil {
					return nil, err
				}
			}
		}
		return t, nil
	case *ast.InterfaceType:
		return pkg.rebindInterface(t, file, owner, source)
	case *ast.ArrayType:
		var err error
		if t.Len != nil {
			t.Len, err = pkg.rebindArrayLength(t.Len, file, owner, source)
			if err != nil {
				return nil, err
			}
		}
		t.Elt, err = pkg.rebindArgument(t.Elt, file, owner, source)
		return t, err
	case *ast.MapType:
		var err error
		t.Key, err = pkg.rebindArgument(t.Key, file, owner, source)
		if err == nil {
			t.Value, err = pkg.rebindArgument(t.Value, file, owner, source)
		}
		return t, err
	case *ast.StructType:
		return pkg.rebindStruct(t, file, owner, source)
	case *ast.ParenExpr:
		var err error
		t.X, err = pkg.rebindArgument(t.X, file, owner, source)
		return t, err
	case *ast.IndexExpr:
		var err error
		t.X, err = pkg.rebindArgument(t.X, file, owner, source)
		if err == nil {
			t.Index, err = pkg.rebindArgument(t.Index, file, owner, source)
		}
		return t, err
	case *ast.IndexListExpr:
		var err error
		t.X, err = pkg.rebindArgument(t.X, file, owner, source)
		for i := range t.Indices {
			if err != nil {
				break
			}
			t.Indices[i], err = pkg.rebindArgument(t.Indices[i], file, owner, source)
		}
		return t, err
	default:
		return nil, fmt.Errorf("unsupported generic type argument %T", expr)
	}
}

func (pkg *sourcePackage) rebindIdent(t *ast.Ident, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	if predeclaredType(t) || owner == pkg {
		return t, nil
	}
	if pkg == pkg.root {
		if owner.sourceImports(source)[localTypeMarker] != "" {
			return nil, fmt.Errorf("import name %s is reserved by modelgen", localTypeMarker)
		}

		return &ast.SelectorExpr{X: ast.NewIdent(localTypeMarker), Sel: t}, nil
	}

	return &ast.SelectorExpr{X: ast.NewIdent(pkg.argumentImport(owner, source, pkg.path)), Sel: t}, nil
}

func (pkg *sourcePackage) rebindInterface(t *ast.InterfaceType, file *ast.File, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	for _, field := range t.Methods.List {
		var err error
		field.Type, err = pkg.rebindArgument(field.Type, file, owner, source)
		if err != nil {
			return nil, err
		}
	}
	if pkg == pkg.root {
		t.Methods.List = append(t.Methods.List, &ast.Field{
			Type: &ast.SelectorExpr{X: ast.NewIdent(localTypeMarker), Sel: ast.NewIdent("interfaceMarker")},
		})
	}

	return t, nil
}

func (pkg *sourcePackage) rebindStruct(t *ast.StructType, file *ast.File, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	for _, field := range t.Fields.List {
		var err error
		field.Type, err = pkg.rebindArgument(field.Type, file, owner, source)
		if err != nil {
			return nil, err
		}
	}
	if pkg == pkg.root {
		// Mark caller-owned anonymous structs until imported type qualification has preserved their unexported field identity.
		t.Fields.List = append(t.Fields.List, &ast.Field{
			Names: []*ast.Ident{ast.NewIdent("_")},
			Type:  &ast.SelectorExpr{X: ast.NewIdent(localTypeMarker), Sel: ast.NewIdent("structMarker")},
		})
	}

	return t, nil
}

func (pkg *sourcePackage) rebindArrayLength(expr ast.Expr, file *ast.File, owner *sourcePackage, source *ast.File) (ast.Expr, error) {
	switch t := expr.(type) {
	case *ast.BasicLit:
		return t, nil
	case *ast.Ident:
		if types.Universe.Lookup(t.Name) != nil {
			return t, nil
		}
		return pkg.rebindArgument(expr, file, owner, source)
	case *ast.SelectorExpr:
		return pkg.rebindArgument(expr, file, owner, source)
	case *ast.ParenExpr:
		var err error
		t.X, err = pkg.rebindArrayLength(t.X, file, owner, source)
		return t, err
	case *ast.UnaryExpr:
		var err error
		t.X, err = pkg.rebindArrayLength(t.X, file, owner, source)
		return t, err
	case *ast.BinaryExpr:
		var err error
		t.X, err = pkg.rebindArrayLength(t.X, file, owner, source)
		if err == nil {
			t.Y, err = pkg.rebindArrayLength(t.Y, file, owner, source)
		}
		return t, err
	case *ast.CallExpr:
		var err error
		t.Fun, err = pkg.rebindArrayLength(t.Fun, file, owner, source)
		for i := range t.Args {
			if err != nil {
				break
			}
			t.Args[i], err = pkg.rebindArrayLength(t.Args[i], file, owner, source)
		}
		return t, err
	default:
		return nil, fmt.Errorf("unsupported array length expression %T", expr)
	}
}

func predeclaredType(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	_, ok = types.Universe.Lookup(id.Name).(*types.TypeName)
	return ok
}

func substituteType(expr ast.Expr, bindings map[string]ast.Expr) (ast.Expr, error) {
	switch t := expr.(type) {
	case *ast.Ident:
		if value, ok := bindings[t.Name]; ok {
			return value, nil
		}
	case *ast.SelectorExpr:
	case *ast.StarExpr:
		var err error
		t.X, err = substituteType(t.X, bindings)
		return t, err
	case *ast.Ellipsis:
		var err error
		t.Elt, err = substituteType(t.Elt, bindings)
		return t, err
	case *ast.ChanType:
		var err error
		t.Value, err = substituteType(t.Value, bindings)
		return t, err
	case *ast.FuncType:
		for _, list := range []*ast.FieldList{t.Params, t.Results} {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				var err error
				field.Type, err = substituteType(field.Type, bindings)
				if err != nil {
					return nil, err
				}
			}
		}
	case *ast.InterfaceType:
		for _, field := range t.Methods.List {
			var err error
			field.Type, err = substituteType(field.Type, bindings)
			if err != nil {
				return nil, err
			}
		}
	case *ast.ArrayType:
		var err error
		t.Elt, err = substituteType(t.Elt, bindings)
		return t, err
	case *ast.MapType:
		var err error
		t.Key, err = substituteType(t.Key, bindings)
		if err == nil {
			t.Value, err = substituteType(t.Value, bindings)
		}
		return t, err
	case *ast.StructType:
		for _, field := range t.Fields.List {
			var err error
			field.Type, err = substituteType(field.Type, bindings)
			if err != nil {
				return nil, err
			}
		}
	case *ast.IndexExpr:
		var err error
		t.X, err = substituteType(t.X, bindings)
		if err == nil {
			t.Index, err = substituteType(t.Index, bindings)
		}
		return t, err
	case *ast.IndexListExpr:
		var err error
		t.X, err = substituteType(t.X, bindings)
		for i := range t.Indices {
			if err != nil {
				break
			}
			t.Indices[i], err = substituteType(t.Indices[i], bindings)
		}
		return t, err
	default:
		return nil, fmt.Errorf("unsupported generic field type %T", expr)
	}
	return expr, nil
}
