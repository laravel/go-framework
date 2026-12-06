package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

type sourceModel struct {
	name         string
	spec         *ast.TypeSpec
	file         *ast.File
	filename     string
	constraint   string
	dependencies []sourceDependency
}

type sourcePackage struct {
	name            string
	dir             string
	path            string
	fset            *token.FileSet
	models          []sourceModel
	files           []*ast.File
	inactiveModels  map[string]bool
	inactiveUnknown bool
	modelsBySource  map[string]map[string]bool
	imports         map[string]*sourcePackage
	metadata        map[string]packageInfo
	names           map[*ast.File]map[string]string
	root            *sourcePackage
}

func (pkg *sourcePackage) findType(name string) (*ast.TypeSpec, *ast.File) {
	for _, file := range pkg.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, item := range gen.Specs {
				spec := item.(*ast.TypeSpec)
				if spec.Name.Name == name {
					return spec, file
				}
			}
		}
	}
	return nil, nil
}

// readPackage ignores generator output, including stale files that don't compile.
func readPackage(dir string) (*sourcePackage, error) {
	pkg, err := readPackageSource(dir, "", token.NewFileSet(), map[string]*sourcePackage{}, map[string]packageInfo{})
	if err != nil {
		return nil, fmt.Errorf("package %q not found", dir)
	}
	pkg.root = pkg
	return pkg, nil
}

func readPackageSource(dir, path string, fset *token.FileSet, imports map[string]*sourcePackage, metadata map[string]packageInfo) (*sourcePackage, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	pkg := &sourcePackage{
		dir: dir, path: path, fset: fset, imports: imports, metadata: metadata,
		names: map[*ast.File]map[string]string{}, inactiveModels: map[string]bool{}, modelsBySource: map[string]map[string]bool{},
	}
	for _, entry := range entries {
		if err := pkg.addSourceFile(dir, entry); err != nil {
			return nil, err
		}
	}
	if pkg.name == "" {
		return nil, fmt.Errorf("%s: no Go package found", dir)
	}
	return pkg, nil
}

func (pkg *sourcePackage) addSourceFile(dir string, entry os.DirEntry) error {
	name := entry.Name()
	if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return nil
	}
	if generatedFile(name) {
		owned, _, err := readOwned(filepath.Join(dir, name))
		if err != nil || owned {
			return err
		}
	}
	matches, err := build.Default.MatchFile(dir, name)
	if err != nil {
		return err
	}
	if !matches {
		pkg.readInactiveModels(filepath.Join(dir, name))
		return nil
	}
	file, err := parser.ParseFile(pkg.fset, filepath.Join(dir, name), nil, parser.ParseComments)
	if err != nil {
		return err
	}
	if pkg.name != "" && pkg.name != file.Name.Name {
		return fmt.Errorf("%s: multiple packages in directory", pkg.fset.Position(file.Pos()))
	}
	pkg.name = file.Name.Name
	pkg.files = append(pkg.files, file)

	return pkg.addModels(file, name)
}

func (pkg *sourcePackage) addModels(file *ast.File, name string) error {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, item := range gen.Specs {
			spec := item.(*ast.TypeSpec)
			if !markedModel(gen, spec) {
				continue
			}
			if _, ok := spec.Type.(*ast.StructType); !ok || spec.TypeParams != nil || spec.Assign.IsValid() {
				return fmt.Errorf("%s: model must be a non-generic named struct", pkg.fset.Position(spec.Pos()))
			}
			buildConstraint, err := sourceConstraint(file, name)
			if err != nil {
				return err
			}
			pkg.models = append(pkg.models, sourceModel{name: spec.Name.Name, spec: spec, file: file, filename: name, constraint: buildConstraint})
			pkg.recordModel(name, spec.Name.Name)
		}
	}

	return nil
}

func (pkg *sourcePackage) readInactiveModels(path string) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
	if err != nil {
		pkg.inactiveUnknown = true
		return
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, item := range gen.Specs {
			spec := item.(*ast.TypeSpec)
			if markedModel(gen, spec) {
				pkg.inactiveModels[spec.Name.Name] = true
				pkg.recordModel(filepath.Base(path), spec.Name.Name)
			}
		}
	}
}

func (pkg *sourcePackage) recordModel(filename, name string) {
	if pkg.modelsBySource[filename] == nil {
		pkg.modelsBySource[filename] = map[string]bool{}
	}
	pkg.modelsBySource[filename][name] = true
}

func markedModel(gen *ast.GenDecl, spec *ast.TypeSpec) bool {
	return hasMarker(spec.Doc) || len(gen.Specs) == 1 && hasMarker(gen.Doc)
}

func hasMarker(group *ast.CommentGroup) bool {
	if group == nil {
		return false
	}
	for _, comment := range group.List {
		if strings.TrimSpace(comment.Text) == "//laravel:model" {
			return true
		}
	}
	return false
}
