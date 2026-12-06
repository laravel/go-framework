package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"sort"
	"strconv"
	"strings"
)

type outputField struct {
	name, column, kind, value string
}

func importedFieldCarrier(field mappedField, alias string) string {
	for _, file := range field.owner.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, item := range gen.Specs {
				spec := item.(*ast.TypeSpec)
				st, ok := spec.Type.(*ast.StructType)
				if !ok || !spec.Name.IsExported() || spec.TypeParams != nil {
					continue
				}
				for _, member := range st.Fields.List {
					if member.Type != field.typ {
						continue
					}
					for _, name := range member.Names {
						if name.IsExported() {
							return alias + "." + spec.Name.Name + "{}." + name.Name
						}
					}
				}
				if name := promotedCarrierField(field, st, map[*ast.StructType]bool{}); name != "" {
					return alias + "." + spec.Name.Name + "{}." + name
				}
				if path := namedCarrierField(field, st, map[*ast.StructType]bool{}); path != "" {
					return alias + "." + spec.Name.Name + "{}." + path
				}
			}
		}
	}
	return ""
}

func namedCarrierField(field mappedField, st *ast.StructType, seen map[*ast.StructType]bool) string {
	if seen[st] {
		return ""
	}
	seen[st] = true
	defer delete(seen, st)
	for _, member := range st.Fields.List {
		for _, name := range member.Names {
			if !name.IsExported() {
				continue
			}
			if member.Type == field.typ {
				return name.Name
			}
			var nested *ast.StructType
			switch typ := member.Type.(type) {
			case *ast.StructType:
				nested = typ
			case *ast.Ident:
				if spec, _ := field.owner.findType(typ.Name); spec != nil && spec.TypeParams == nil {
					nested, _ = spec.Type.(*ast.StructType)
				}
			}
			if nested != nil {
				if path := namedCarrierField(field, nested, seen); path != "" {
					return name.Name + "." + path
				}
			}
		}
	}
	return ""
}

func promotedCarrierField(field mappedField, st *ast.StructType, seen map[*ast.StructType]bool) string {
	if seen[st] {
		return ""
	}
	seen[st] = true
	for _, member := range st.Fields.List {
		if member.Type == field.typ {
			for _, name := range member.Names {
				if name.IsExported() {
					return name.Name
				}
			}
		}
	}
	var embedded *ast.Field
	for _, member := range st.Fields.List {
		if len(member.Names) == 0 {
			if embedded != nil {
				return ""
			}
			embedded = member
		}
	}
	if embedded == nil {
		return ""
	}
	id, ok := embedded.Type.(*ast.Ident)
	if !ok {
		return ""
	}
	spec, _ := field.owner.findType(id.Name)
	if spec == nil || spec.TypeParams != nil {
		return ""
	}
	nested, ok := spec.Type.(*ast.StructType)
	if !ok {
		return ""
	}
	name := promotedCarrierField(field, nested, seen)
	if name == "" {
		return ""
	}
	for _, member := range st.Fields.List {
		for _, declared := range member.Names {
			if declared.Name == name {
				return ""
			}
		}
	}
	if structHasMethod(field.owner, st, name) {
		return ""
	}
	return name
}

func structHasMethod(owner *sourcePackage, st *ast.StructType, name string) bool {
	typeName := ""
	for _, file := range owner.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, item := range gen.Specs {
				spec := item.(*ast.TypeSpec)
				if spec.Type == st {
					typeName = spec.Name.Name
				}
			}
		}
	}
	for _, file := range owner.files {
		for _, decl := range file.Decls {
			method, ok := decl.(*ast.FuncDecl)
			if !ok || method.Recv == nil || method.Name.Name != name || len(method.Recv.List) == 0 {
				continue
			}
			receiver := method.Recv.List[0].Type
			if pointer, ok := receiver.(*ast.StarExpr); ok {
				receiver = pointer.X
			}
			if id := embeddedName(receiver); id != nil && id.Name == typeName {
				return true
			}
		}
	}
	return false
}

type inferredField struct {
	carrier, constraint string
	nullable            bool
}

func (pkg *sourcePackage) render(m sourceModel) ([]byte, error) {
	mapped, err := pkg.mappedFields(m.spec.Type.(*ast.StructType), m.file, map[*ast.StructType]bool{}, nil)
	if err != nil {
		return nil, err
	}
	fields, used, inference, err := pkg.renderedFields(m, mapped)
	if err != nil {
		return nil, err
	}
	source, err := pkg.modelFile(m, fields, used, inference)
	if err != nil {
		return nil, err
	}

	return format.Source(source)
}

func (pkg *sourcePackage) renderedFields(m sourceModel, mapped []mappedField) ([]outputField, map[string]string, []inferredField, error) {
	used := map[string]string{"laravelmodel": "go.laravel.com/model"}
	seen := map[string]bool{}
	var fields []outputField
	var inference []inferredField
	for _, field := range mapped {
		if seen[field.name] {
			return nil, nil, nil, fmt.Errorf("%s: generated field %s collides with another field", pkg.fset.Position(field.typ.Pos()), field.name)
		}
		seen[field.name] = true
		out, inferred, err := pkg.fieldOutput(m, field, used, len(inference))
		if err != nil {
			return nil, nil, nil, err
		}
		fields = append(fields, out)
		if inferred != nil {
			inference = append(inference, *inferred)
		}
	}

	return fields, used, inference, nil
}

func (pkg *sourcePackage) fieldOutput(m sourceModel, field mappedField, used map[string]string, inferredCount int) (outputField, *inferredField, error) {
	kind, value, valueFile, valueOwner := fieldKind(field)
	if err := pkg.prepareLocalType(field, value, valueOwner); err != nil {
		return outputField{}, nil, err
	}
	text, value, imports, inferred, err := pkg.printedType(m, field, kind, value, valueFile, valueOwner, used, inferredCount)
	if err != nil {
		return outputField{}, nil, err
	}
	out := outputField{name: field.name, column: field.column, kind: kind, value: text}
	if inferred != nil {
		return out, inferred, nil
	}
	if err := noteImports(pkg, value, kind, imports, used); err != nil {
		return outputField{}, nil, err
	}

	return out, nil, nil
}

func fieldKind(field mappedField) (string, ast.Expr, *ast.File, *sourcePackage) {
	value, file, owner := field.typ, field.file, field.owner
	if inner, innerFile, innerOwner, ok := owner.nullableType(value, file, map[string]bool{}, nil); ok {
		return "NullableField", inner, innerFile, innerOwner
	}
	if owner.timeAlias(value, file, map[string]bool{}, nil) {
		return "DateTimeField", value, file, owner
	}
	if classified := owner.scalarField(value, file, map[string]bool{}, nil); classified != "" {
		return classified, value, file, owner
	}

	return "Field", value, file, owner
}

func (pkg *sourcePackage) prepareLocalType(field mappedField, value ast.Expr, owner *sourcePackage) error {
	if owner != pkg {
		return nil
	}
	ast.Inspect(value, func(node ast.Node) bool {
		if st, ok := node.(*ast.StructType); ok {
			removeLocalStructMarker(st)
		}
		if iface, ok := node.(*ast.InterfaceType); ok {
			removeLocalInterfaceMarker(iface)
		}

		return true
	})
	if id := undeclaredTypeName(pkg, value); id != nil {
		return fmt.Errorf("%s: field %s has type %s, which is not declared in this package: use a normal import", pkg.fset.Position(id.Pos()), field.name, id.Name)
	}

	return nil
}

func (pkg *sourcePackage) printedType(m sourceModel, field mappedField, kind string, value ast.Expr, valueFile *ast.File, valueOwner *sourcePackage, used map[string]string, inferredCount int) (string, ast.Expr, map[string]string, *inferredField, error) {
	imports := maps.Clone(valueOwner.sourceImports(valueFile))
	var typeText bytes.Buffer
	if err := format.Node(&typeText, pkg.fset, value); err != nil {
		return "", nil, nil, nil, err
	}
	if valueOwner == pkg || kind == "DateTimeField" {
		return typeText.String(), value, imports, nil, nil
	}

	return pkg.importedType(m, field, kind, value, valueOwner, imports, used, typeText.String(), inferredCount)
}

func (pkg *sourcePackage) importedType(m sourceModel, field mappedField, kind string, value ast.Expr, valueOwner *sourcePackage, imports, used map[string]string, formatted string, inferredCount int) (string, ast.Expr, map[string]string, *inferredField, error) {
	copyExpr, err := parser.ParseExpr(formatted)
	if err != nil {
		return "", nil, nil, nil, err
	}
	alias := freeAlias(used, imports, "modelgenexternal", valueOwner.path)
	copyExpr, err = qualifyImportedType(copyExpr, alias)
	if err != nil {
		text, inferred, inferErr := pkg.inferField(m, field, kind, value, alias, imports, used, inferredCount, err)
		return text, value, imports, inferred, inferErr
	}
	imports[alias] = valueOwner.path
	var typeText bytes.Buffer
	if err := format.Node(&typeText, token.NewFileSet(), copyExpr); err != nil {
		return "", nil, nil, nil, err
	}

	return typeText.String(), copyExpr, imports, nil, nil
}

func (pkg *sourcePackage) inferField(m sourceModel, field mappedField, kind string, value ast.Expr, alias string, imports, used map[string]string, inferredCount int, qualifyErr error) (string, *inferredField, error) {
	carrier, carrierAlias, err := pkg.fieldCarrier(m, field, alias, imports, used)
	if err != nil {
		return "", nil, err
	}
	var unexported *unexportedNameError
	if inferenceConstraint(kind) == "" || carrier == "" || !errors.As(qualifyErr, &unexported) {
		return "", nil, fmt.Errorf("%s: %w", pkg.fset.Position(value.Pos()), qualifyErr)
	}
	if strings.HasPrefix(carrier, carrierAlias+".") {
		used[carrierAlias] = field.owner.path
	}

	return fmt.Sprintf("modelgenType%d", inferredCount), &inferredField{carrier, inferenceConstraint(kind), kind == "NullableField"}, nil
}

func (pkg *sourcePackage) fieldCarrier(m sourceModel, field mappedField, alias string, imports, used map[string]string) (string, string, error) {
	carrier := ""
	carrierAlias := alias
	if field.owner != pkg {
		carrierAlias = freeAlias(used, imports, "modelgencarrier", field.owner.path)
		carrier = importedFieldCarrier(field, carrierAlias)
	}
	if carrier == "" && field.owner == pkg {
		for _, member := range m.spec.Type.(*ast.StructType).Fields.List {
			if member.Type != field.typ {
				continue
			}
			for _, name := range member.Names {
				if name.Name == field.name {
					carrier = m.name + "{}." + name.Name
				}
			}
		}
	}
	if carrier != "" || field.carrier == nil {
		return carrier, carrierAlias, nil
	}
	var text bytes.Buffer
	if err := format.Node(&text, pkg.fset, field.carrier); err != nil {
		return "", "", err
	}
	var importErr error
	ast.Inspect(field.carrier, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		path := pkg.sourceImports(field.carrierFile)[id.Name]
		if path == "" || used[id.Name] != "" && used[id.Name] != path {
			importErr = fmt.Errorf("%s: cannot use carrier import %s", pkg.fset.Position(id.Pos()), id.Name)
		} else {
			used[id.Name] = path
		}

		return true
	})
	if importErr != nil {
		return "", "", importErr
	}

	return text.String() + "{}." + field.carrierName, carrierAlias, nil
}

func inferenceConstraint(kind string) string {
	switch kind {
	case "Field", "NullableField":
		return "any"
	case "NumericField":
		return "laravelmodel.Number"
	case "StringField":
		return "~string"
	case "BooleanField":
		return "~bool"
	}

	return ""
}

func freeAlias(used, imports map[string]string, prefix, path string) string {
	alias := prefix
	for i := 2; aliasInUse(used, imports, alias, path); i++ {
		alias = fmt.Sprintf("%s%d", prefix, i)
	}

	return alias
}

func aliasInUse(used, imports map[string]string, alias, path string) bool {
	if imports[alias] != "" {
		return true
	}
	existing := used[alias]
	return existing != "" && existing != path
}

func noteImports(pkg *sourcePackage, value ast.Expr, kind string, imports, used map[string]string) error {
	if kind == "DateTimeField" {
		return nil
	}
	var importErr error
	ast.Inspect(value, func(n ast.Node) bool {
		selector, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		path, ok := imports[id.Name]
		if !ok || id.Name == "laravelmodel" {
			importErr = fmt.Errorf("%s: cannot resolve import %s", pkg.fset.Position(id.Pos()), id.Name)
		} else if existing, exists := used[id.Name]; exists && existing != path {
			importErr = fmt.Errorf("%s: import alias %s refers to both %s and %s", pkg.fset.Position(id.Pos()), id.Name, existing, path)
		} else {
			used[id.Name] = path
		}

		return true
	})

	return importErr
}

func (pkg *sourcePackage) modelFile(m sourceModel, fields []outputField, used map[string]string, inference []inferredField) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n// modelgen: source=%s model=%s\n", generatedHeader, strconv.Quote(m.filename), strconv.Quote(m.name))
	for _, dep := range m.dependencies {
		fmt.Fprintf(&b, "// modelgen: dependency=%s", strconv.Quote(dep.filename))
		if dep.importPath != "" {
			fmt.Fprintf(&b, " package=%s", strconv.Quote(dep.importPath))
		}
		fmt.Fprintf(&b, " digest=%s\n", dep.digest)
	}
	b.WriteByte('\n')
	if m.constraint != "" {
		fmt.Fprintf(&b, "//go:build %s\n\n", m.constraint)
	}
	fmt.Fprintf(&b, "package %s\n\nimport (\n", pkg.name)
	aliases := make([]string, 0, len(used))
	for alias := range used {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		fmt.Fprintf(&b, "%s %q\n", alias, used[alias])
	}
	b.WriteString(")\n\n")
	if err := writeFieldSet(&b, pkg, m, fields, inference); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

func writeFieldSet(b *bytes.Buffer, pkg *sourcePackage, m sourceModel, fields []outputField, inference []inferredField) error {
	if len(inference) == 0 {
		fmt.Fprintf(b, "var %sFields = struct {\n", m.name)
		writeFieldLiterals(b, m, fields)
		return nil
	}
	if err := writeInferenceFunc(b, pkg, m, fields, inference); err != nil {
		return err
	}
	writeFieldLiterals(b, m, fields)
	writeInferenceCall(b, m, inference)
	return nil
}

func writeInferenceFunc(b *bytes.Buffer, pkg *sourcePackage, m sourceModel, fields []outputField, inference []inferredField) error {
	helper := "modelgen" + m.name + "Fields"
	for _, file := range pkg.files {
		if file.Scope.Lookup(helper) != nil {
			return fmt.Errorf("%s: generated identifier %s collides with a declaration", pkg.fset.Position(m.spec.Pos()), helper)
		}
	}
	fmt.Fprintf(b, "func %s[", helper)
	for i, item := range inference {
		writeListSep(b, i)
		fmt.Fprintf(b, "modelgenType%d %s", i, item.constraint)
		if item.nullable {
			fmt.Fprintf(b, ", modelgenPointer%d ~*modelgenType%d", i, i)
		}
	}
	b.WriteString("](")
	for i, item := range inference {
		writeListSep(b, i)
		if item.nullable {
			fmt.Fprintf(b, "_ modelgenPointer%d", i)
			continue
		}
		fmt.Fprintf(b, "_ modelgenType%d", i)
	}
	b.WriteString(") struct {\n")
	for _, f := range fields {
		fmt.Fprintf(b, "%s %s\n", f.name, fieldType(m.name, f))
	}
	b.WriteString("} {\nreturn struct {\n")
	return nil
}

func writeListSep(b *bytes.Buffer, i int) {
	if i > 0 {
		b.WriteString(", ")
	}
}

func writeFieldLiterals(b *bytes.Buffer, m sourceModel, fields []outputField) {
	for _, f := range fields {
		fmt.Fprintf(b, "%s %s\n", f.name, fieldType(m.name, f))
	}
	b.WriteString("}{\n")
	for _, f := range fields {
		fmt.Fprintf(b, "%s: laravelmodel.New%s[%s](%q),\n", f.name, f.kind, fieldTypeArgs(m.name, f), f.column)
	}
	b.WriteString("}\n")
}

func writeInferenceCall(b *bytes.Buffer, m sourceModel, inference []inferredField) {
	carriers := make([]string, 0, len(inference))
	for _, item := range inference {
		carriers = append(carriers, item.carrier)
	}
	fmt.Fprintf(b, "}\n\nvar %sFields = modelgen%sFields(%s)\n", m.name, m.name, strings.Join(carriers, ", "))
}

// undeclaredTypeName is a bare name in p that is not declared there. A dot import can see it; the generated file cannot.
func undeclaredTypeName(p *sourcePackage, expr ast.Expr) *ast.Ident {
	switch t := expr.(type) {
	case nil:
		return nil
	case *ast.Ident:
		if predeclaredType(t) {
			return nil
		}
		if spec, _ := p.findType(t.Name); spec != nil {
			return nil
		}
		return t
	case *ast.SelectorExpr:
		return nil
	case *ast.StarExpr:
		return undeclaredTypeName(p, t.X)
	case *ast.Ellipsis:
		return undeclaredTypeName(p, t.Elt)
	case *ast.ArrayType:
		return undeclaredTypeName(p, t.Elt)
	case *ast.ChanType:
		return undeclaredTypeName(p, t.Value)
	case *ast.MapType:
		if id := undeclaredTypeName(p, t.Key); id != nil {
			return id
		}
		return undeclaredTypeName(p, t.Value)
	case *ast.ParenExpr:
		return undeclaredTypeName(p, t.X)
	case *ast.IndexExpr:
		if id := undeclaredTypeName(p, t.X); id != nil {
			return id
		}
		return undeclaredTypeName(p, t.Index)
	case *ast.IndexListExpr:
		if id := undeclaredTypeName(p, t.X); id != nil {
			return id
		}
		for _, index := range t.Indices {
			if id := undeclaredTypeName(p, index); id != nil {
				return id
			}
		}
		return nil
	case *ast.FuncType:
		if id := undeclaredFieldTypes(p, t.Params); id != nil {
			return id
		}
		return undeclaredFieldTypes(p, t.Results)
	case *ast.StructType:
		return undeclaredFieldTypes(p, t.Fields)
	case *ast.InterfaceType:
		return undeclaredFieldTypes(p, t.Methods)
	default:
		return nil
	}
}

func undeclaredFieldTypes(p *sourcePackage, list *ast.FieldList) *ast.Ident {
	if list == nil {
		return nil
	}
	for _, field := range list.List {
		if id := undeclaredTypeName(p, field.Type); id != nil {
			return id
		}
	}
	return nil
}

func fieldType(model string, f outputField) string {
	return "laravelmodel." + f.kind + "[" + fieldTypeArgs(model, f) + "]"
}

func fieldTypeArgs(model string, f outputField) string {
	if f.kind == "DateTimeField" {
		return model
	}
	return model + ", " + f.value
}

func (pkg *sourcePackage) scalarField(expr ast.Expr, file *ast.File, seen map[string]bool, sources map[*ast.File]bool) string {
	switch t := expr.(type) {
	case *ast.IndexExpr:
		return pkg.genericScalar(t.X, file, seen, sources)
	case *ast.IndexListExpr:
		return pkg.genericScalar(t.X, file, seen, sources)
	}
	if selector, ok := expr.(*ast.SelectorExpr); ok {
		id, ok := selector.X.(*ast.Ident)
		if !ok {
			return ""
		}
		if id.Name == localTypeMarker && pkg.root != nil {
			return pkg.root.scalarField(selector.Sel, file, seen, sources)
		}
		path := pkg.sourceImports(file)[id.Name]
		if path == "" || path == "time" {
			return ""
		}
		imported, err := pkg.importPackage(path)
		if err != nil {
			return ""
		}
		return imported.scalarField(selector.Sel, file, seen, sources)
	}
	id, ok := expr.(*ast.Ident)
	if !ok {
		return ""
	}
	switch id.Name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64", "byte", "rune":
		return "NumericField"
	case "string":
		return "StringField"
	case "bool":
		return "BooleanField"
	}
	key := pkg.path + ":" + id.Name
	if seen[key] {
		return ""
	}
	seen[key] = true
	if spec, source := pkg.findType(id.Name); spec != nil {
		if sources != nil {
			sources[source] = true
		}
		return pkg.scalarField(spec.Type, source, seen, sources)
	}
	return ""
}
