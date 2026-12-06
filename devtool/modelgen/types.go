package main

import (
	"fmt"
	"go/ast"
	"go/types"
)

// unexportedNameError is an imported name that is not exported. The generator may infer it from a value.
type unexportedNameError struct{ msg string }

func (e *unexportedNameError) Error() string { return e.msg }

// unsupportedTypeError is an imported type the generator cannot print.
type unsupportedTypeError struct{ msg string }

func (e *unsupportedTypeError) Error() string { return e.msg }

func (pkg *sourcePackage) nullableType(expr ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) (ast.Expr, *ast.File, *sourcePackage, bool) {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return t.X, file, pkg, true
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			break
		}
		if id.Name == localTypeMarker && pkg.root != nil {
			return pkg.root.nullableType(t.Sel, file, seen, sources)
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "" || path == "time" {
			break
		}
		imported, err := pkg.importPackage(path)
		if err == nil {
			return imported.nullableType(t.Sel, file, seen, sources)
		}
	case *ast.Ident:
		key := pkg.path + ":" + t.Name
		if seen[key] {
			break
		}
		seen[key] = true
		if spec, source := pkg.findType(t.Name); spec != nil {
			if sources != nil {
				sources[source] = true
			}
			return pkg.nullableType(spec.Type, source, seen, sources)
		}
	}
	return nil, file, pkg, false
}

// timeAlias recognizes only aliases, not distinct defined types based on time.Time.
func (pkg *sourcePackage) timeAlias(expr ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			return false
		}
		if id.Name == localTypeMarker && pkg.root != nil {
			return pkg.root.timeAlias(t.Sel, file, seen, sources)
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "time" {
			return t.Sel.Name == "Time"
		}
		if path == "" {
			return false
		}
		imported, err := pkg.importPackage(path)
		if err != nil {
			return false
		}
		return imported.timeAlias(t.Sel, file, seen, sources)
	case *ast.Ident:
		key := pkg.path + ":" + t.Name
		if seen[key] {
			return false
		}
		seen[key] = true
		spec, source := pkg.findType(t.Name)
		if spec == nil || !spec.Assign.IsValid() {
			return false
		}
		if sources != nil {
			sources[source] = true
		}
		return pkg.timeAlias(spec.Type, source, seen, sources)
	default:
		return false
	}
}

func removeLocalStructMarker(t *ast.StructType) bool {
	n := len(t.Fields.List)
	if n == 0 {
		return false
	}
	last := t.Fields.List[n-1]
	if len(last.Names) != 1 || last.Names[0].Name != "_" {
		return false
	}
	selector, ok := last.Type.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := selector.X.(*ast.Ident)
	if !ok || id.Name != localTypeMarker || selector.Sel.Name != "structMarker" {
		return false
	}
	t.Fields.List = t.Fields.List[:n-1]
	return true
}

func removeLocalInterfaceMarker(t *ast.InterfaceType) bool {
	n := len(t.Methods.List)
	if n == 0 {
		return false
	}
	last := t.Methods.List[n-1]
	selector, ok := last.Type.(*ast.SelectorExpr)
	if !ok || len(last.Names) != 0 {
		return false
	}
	id, ok := selector.X.(*ast.Ident)
	if !ok || id.Name != localTypeMarker || selector.Sel.Name != "interfaceMarker" {
		return false
	}
	t.Methods.List = t.Methods.List[:n-1]
	return true
}

// qualifyImportedType makes types declared in an embedded package refer to
// that package from the generated file.
func qualifyImportedType(expr ast.Expr, alias string) (ast.Expr, error) {
	switch t := expr.(type) {
	case *ast.Ident:
		if types.Universe.Lookup(t.Name) != nil {
			return t, nil
		}
		if !t.IsExported() {
			return nil, &unexportedNameError{msg: fmt.Sprintf("imported field type %s is not exported", t.Name)}
		}
		return &ast.SelectorExpr{X: ast.NewIdent(alias), Sel: t}, nil
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && id.Name == localTypeMarker {
			return t.Sel, nil
		}
		return t, nil
	case *ast.StarExpr:
		var err error
		t.X, err = qualifyImportedType(t.X, alias)
		return t, err
	case *ast.Ellipsis:
		var err error
		t.Elt, err = qualifyImportedType(t.Elt, alias)
		return t, err
	case *ast.ChanType:
		var err error
		t.Value, err = qualifyImportedType(t.Value, alias)
		return t, err
	case *ast.FuncType:
		for _, list := range []*ast.FieldList{t.Params, t.Results} {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				var err error
				field.Type, err = qualifyImportedType(field.Type, alias)
				if err != nil {
					return nil, err
				}
			}
		}
		return t, nil
	case *ast.InterfaceType:
		return qualifyInterface(t, alias)
	case *ast.ArrayType:
		var err error
		if t.Len != nil {
			t.Len, err = qualifyArrayLength(t.Len, alias)
			if err != nil {
				return nil, err
			}
		}
		t.Elt, err = qualifyImportedType(t.Elt, alias)
		return t, err
	case *ast.MapType:
		key, err := qualifyImportedType(t.Key, alias)
		if err != nil {
			return nil, err
		}
		t.Key = key
		t.Value, err = qualifyImportedType(t.Value, alias)
		return t, err
	case *ast.StructType:
		return qualifyStruct(t, alias)
	case *ast.ParenExpr:
		var err error
		t.X, err = qualifyImportedType(t.X, alias)
		return t, err
	case *ast.IndexExpr:
		x, err := qualifyImportedType(t.X, alias)
		if err != nil {
			return nil, err
		}
		t.X = x
		t.Index, err = qualifyImportedType(t.Index, alias)
		return t, err
	case *ast.IndexListExpr:
		x, err := qualifyImportedType(t.X, alias)
		if err != nil {
			return nil, err
		}
		t.X = x
		for i := range t.Indices {
			t.Indices[i], err = qualifyImportedType(t.Indices[i], alias)
			if err != nil {
				return nil, err
			}
		}
		return t, nil
	default:
		return nil, &unsupportedTypeError{msg: fmt.Sprintf("unsupported imported field type %T", expr)}
	}
}

func qualifyInterface(t *ast.InterfaceType, alias string) (ast.Expr, error) {
	local := removeLocalInterfaceMarker(t)
	for _, field := range t.Methods.List {
		for _, name := range field.Names {
			if !local && !name.IsExported() {
				return nil, &unexportedNameError{msg: fmt.Sprintf("imported anonymous interface method %s is not exported", name.Name)}
			}
		}
		var err error
		field.Type, err = qualifyImportedType(field.Type, alias)
		if err != nil {
			return nil, err
		}
	}

	return t, nil
}

func qualifyStruct(t *ast.StructType, alias string) (ast.Expr, error) {
	local := removeLocalStructMarker(t)
	for _, field := range t.Fields.List {
		names := field.Names
		if len(names) == 0 {
			name := embeddedName(field.Type)
			if name == nil {
				return nil, &unsupportedTypeError{msg: "unsupported imported embedded field"}
			}
			names = []*ast.Ident{name}
		}
		for _, name := range names {
			if !local && !name.IsExported() {
				return nil, &unexportedNameError{msg: fmt.Sprintf("imported anonymous struct field %s is not exported", name.Name)}
			}
		}
		var err error
		field.Type, err = qualifyImportedType(field.Type, alias)
		if err != nil {
			return nil, err
		}
	}

	return t, nil
}

func qualifyArrayLength(expr ast.Expr, alias string) (ast.Expr, error) {
	switch t := expr.(type) {
	case *ast.BasicLit:
		return t, nil
	case *ast.Ident, *ast.SelectorExpr:
		return qualifyImportedType(expr, alias)
	case *ast.ParenExpr:
		var err error
		t.X, err = qualifyArrayLength(t.X, alias)
		return t, err
	case *ast.UnaryExpr:
		var err error
		t.X, err = qualifyArrayLength(t.X, alias)
		return t, err
	case *ast.BinaryExpr:
		var err error
		t.X, err = qualifyArrayLength(t.X, alias)
		if err == nil {
			t.Y, err = qualifyArrayLength(t.Y, alias)
		}
		return t, err
	case *ast.CallExpr:
		var err error
		t.Fun, err = qualifyArrayLength(t.Fun, alias)
		for i := range t.Args {
			if err != nil {
				break
			}
			t.Args[i], err = qualifyArrayLength(t.Args[i], alias)
		}
		return t, err
	default:
		return nil, fmt.Errorf("unsupported imported array length expression %T", expr)
	}
}
