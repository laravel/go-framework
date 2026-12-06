package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"reflect"
	"strconv"

	"go.laravel.com/internal/columnmap"
)

type mappedField struct {
	name, column string
	typ          ast.Expr
	file         *ast.File
	owner        *sourcePackage
	carrier      ast.Expr
	carrierFile  *ast.File
	carrierName  string
}

type mappingPayload struct {
	field mappedField
	pos   token.Pos
}

func (pkg *sourcePackage) mappedFields(st *ast.StructType, file *ast.File, visiting map[*ast.StructType]bool, sources map[*ast.File]bool) ([]mappedField, error) {
	tree, _, err := pkg.fieldTree(st, file, visiting, sources)
	var columns []columnmap.Column[mappingPayload]
	if err == nil {
		columns, err = columnmap.Columns(tree)
	}
	if err != nil {
		if invalid, ok := err.(*columnmap.NotFlattenableError[mappingPayload]); ok {
			return nil, fmt.Errorf("%s: db embed requires a struct value", pkg.fset.Position(invalid.Payload.pos))
		}
		return nil, err
	}
	fields := make([]mappedField, 0, len(columns))
	for _, col := range columns {
		field := col.Payload.field
		field.name = col.Prefix + col.Name
		field.column = col.Column
		fields = append(fields, field)
	}
	return fields, nil
}

func (pkg *sourcePackage) fieldTree(st *ast.StructType, file *ast.File, visiting map[*ast.StructType]bool, sources map[*ast.File]bool) ([]columnmap.Field[mappingPayload], bool, error) {
	if visiting[st] {
		return nil, false, fmt.Errorf("%s: recursive embedded struct", pkg.fset.Position(st.Pos()))
	}
	visiting[st] = true
	defer delete(visiting, st)
	if sources != nil {
		sources[file] = true
	}
	var fields []columnmap.Field[mappingPayload]
	for _, field := range st.Fields.List {
		mapped, invalid, err := pkg.mapStructField(field, file, visiting, sources)
		if err != nil {
			return nil, false, err
		}
		fields = append(fields, mapped...)
		if invalid {
			return fields, true, nil
		}
	}
	return fields, false, nil
}

func (pkg *sourcePackage) mapStructField(field *ast.Field, file *ast.File, visiting map[*ast.StructType]bool, sources map[*ast.File]bool) ([]columnmap.Field[mappingPayload], bool, error) {
	tag, relationship, err := dbColumn(field)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", pkg.fset.Position(field.Pos()), err)
	}
	names := field.Names
	anonymous := len(names) == 0
	if len(names) == 0 {
		name := embeddedName(field.Type)
		if name == nil {
			return nil, false, fmt.Errorf("%s: unsupported embedded field", pkg.fset.Position(field.Pos()))
		}
		names = []*ast.Ident{name}
	}
	var result []columnmap.Field[mappingPayload]
	for _, name := range names {
		invalid := false
		mapped := columnmap.Field[mappingPayload]{
			Name: name.Name, DBTag: tag, HasModelTag: relationship, Exported: name.IsExported(), Anonymous: anonymous,
			Promotable: anonymous, Payload: mappingPayload{field: mappedField{name: name.Name, typ: field.Type, file: file, owner: pkg}, pos: field.Pos()},
		}
		promote, flatten := columnmap.NestedMode(mapped)
		if promote || flatten {
			typ, typeFile, owner := field.Type, file, pkg
			innerType, innerFile, innerOwner, pointer := pkg.nullableType(typ, file, map[string]bool{}, sources)
			// An unexported or non-promoted pointer cannot be walked. Exported promoted pointers unwrap first.
			if pointer && (!promote || !name.IsExported()) {
				mapped.Promotable = false
			} else {
				if pointer {
					typ, typeFile, owner = innerType, innerFile, innerOwner
				}
				inner, resolvedFile, resolvedOwner, err := owner.structType(typ, typeFile, map[string]bool{}, sources)
				if err != nil {
					return nil, false, err
				}
				mapped.Promotable = promote && inner != nil
				mapped.Flattenable = !pointer && inner != nil
				if inner != nil {
					mapped.Nested, invalid, err = resolvedOwner.fieldTree(inner, resolvedFile, visiting, sources)
					if err != nil {
						return nil, false, err
					}
					pkg.carryNested(mapped.Nested, inner, typ, file)
				}
			}
		}
		// Promotable may have changed, which can turn a rejected promotion into a flatten.
		_, flatten = columnmap.NestedMode(mapped)
		result = append(result, mapped)
		// Stop so a later field error does not hide this embed.
		if invalid || (flatten && !mapped.Flattenable) {
			return result, true, nil
		}
	}
	return result, false, nil
}

func dbColumn(field *ast.Field) (string, bool, error) {
	tag := reflect.StructTag("")
	if field.Tag != nil {
		raw, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			return "", false, err
		}
		tag = reflect.StructTag(raw)
	}
	_, relationship := tag.Lookup("model")
	return tag.Get("db"), relationship, nil
}

func (pkg *sourcePackage) carryNested(nested []columnmap.Field[mappingPayload], inner *ast.StructType, typ ast.Expr, file *ast.File) {
	if pkg != pkg.root {
		return
	}
	switch typ.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
		assignStructCarriers(nested, inner, typ, file)
	}
}

func assignStructCarriers(fields []columnmap.Field[mappingPayload], st *ast.StructType, carrier ast.Expr, file *ast.File) {
	for i := range fields {
		field := &fields[i].Payload.field
		for _, member := range st.Fields.List {
			if member.Type != field.typ {
				continue
			}
			for _, name := range member.Names {
				if name.Name == field.name && name.IsExported() {
					field.carrier = carrier
					field.carrierFile = file
					field.carrierName = name.Name
				}
			}
		}
	}
}

func embeddedName(expr ast.Expr) *ast.Ident {
	if pointer, ok := expr.(*ast.StarExpr); ok {
		expr = pointer.X
	}
	switch t := expr.(type) {
	case *ast.Ident:
		return t
	case *ast.SelectorExpr:
		return t.Sel
	case *ast.IndexExpr:
		return embeddedName(t.X)
	case *ast.IndexListExpr:
		return embeddedName(t.X)
	}
	return nil
}

// structType resolves local named struct types without loading application code.
func (pkg *sourcePackage) structType(expr ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) (*ast.StructType, *ast.File, *sourcePackage, error) {
	switch t := expr.(type) {
	case *ast.StructType:
		return t, file, pkg, nil
	case *ast.IndexExpr:
		return pkg.genericStruct(t.X, []ast.Expr{t.Index}, file, seen, sources)
	case *ast.IndexListExpr:
		return pkg.genericStruct(t.X, t.Indices, file, seen, sources)
	case *ast.Ident:
		return pkg.namedStruct(t, file, seen, sources)
	case *ast.SelectorExpr:
		return pkg.importedStruct(t, file, sources)
	default:
		return nil, file, pkg, nil
	}
}

func (pkg *sourcePackage) namedStruct(t *ast.Ident, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) (*ast.StructType, *ast.File, *sourcePackage, error) {
	if seen[t.Name] {
		return nil, nil, nil, fmt.Errorf("%s: recursive type %s", pkg.fset.Position(t.Pos()), t.Name)
	}
	seen[t.Name] = true
	spec, source := pkg.findType(t.Name)
	if spec == nil {
		return nil, file, pkg, nil
	}
	if sources != nil {
		sources[source] = true
	}
	// A defined type based on time.Time has the same struct fields, but isn't time.Time itself and is therefore embedded by db.Fields.
	if !spec.Assign.IsValid() && pkg.timeAlias(spec.Type, source, map[string]bool{}, nil) {
		return pkg.timeStruct(sources)
	}

	return pkg.structType(spec.Type, source, seen, sources)
}

func (pkg *sourcePackage) timeStruct(sources map[*ast.File]bool) (*ast.StructType, *ast.File, *sourcePackage, error) {
	timePackage, err := pkg.importPackage("time")
	if err != nil {
		return nil, nil, nil, err
	}
	timeSpec, timeFile := timePackage.findType("Time")
	if timeSpec == nil {
		return nil, nil, nil, fmt.Errorf("time.Time source is unavailable")
	}

	return timePackage.structType(timeSpec.Type, timeFile, map[string]bool{}, sources)
}

func (pkg *sourcePackage) importedStruct(t *ast.SelectorExpr, file *ast.File, sources map[*ast.File]bool) (*ast.StructType, *ast.File, *sourcePackage, error) {
	id, ok := t.X.(*ast.Ident)
	if !ok {
		return nil, nil, nil, fmt.Errorf("%s: invalid imported type", pkg.fset.Position(t.Pos()))
	}
	if t.Sel.Name == "Time" && pkg.sourceImports(file)[id.Name] == "time" {
		return nil, file, pkg, nil
	}
	path, ok := pkg.sourceImports(file)[id.Name]
	if !ok {
		return nil, nil, nil, fmt.Errorf("%s: cannot resolve import %s", pkg.fset.Position(id.Pos()), id.Name)
	}
	imported, err := pkg.importPackage(path)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", pkg.fset.Position(t.Pos()), err)
	}

	return imported.structType(t.Sel, file, map[string]bool{}, sources)
}
