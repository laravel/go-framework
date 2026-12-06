package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type sourceDependency struct {
	filename   string
	digest     string
	importPath string
}

// dependencyDigest tracks declarations that affect generated field types and
// mappings, without depending on source formatting or unrelated function bodies.
func dependencyDigest(fset *token.FileSet, file *ast.File) (string, error) {
	var b bytes.Buffer
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE && gen.Tok != token.IMPORT {
			continue
		}
		if err := format.Node(&b, fset, gen); err != nil {
			return "", err
		}
		b.WriteByte('\n')
	}
	return fmt.Sprintf("%x", sha256.Sum256(b.Bytes())), nil
}

func (pkg *sourcePackage) sourceDependencies(sources map[*ast.File]bool) ([]sourceDependency, error) {
	root, err := filepath.Abs(pkg.dir)
	if err != nil {
		return nil, err
	}
	var deps []sourceDependency
	for file := range sources {
		path, err := filepath.Abs(pkg.fset.Position(file.Pos()).Filename)
		if err != nil {
			return nil, err
		}
		importPath := ""
		if filepath.Dir(path) != root {
			for name, imported := range pkg.imports {
				if slices.Contains(imported.files, file) {
					importPath = name
				}
				if importPath != "" {
					break
				}
			}
			if importPath == "" {
				return nil, fmt.Errorf("cannot identify package for dependency %s", path)
			}
		}
		digest, err := dependencyDigest(pkg.fset, file)
		if err != nil {
			return nil, err
		}
		deps = append(deps, sourceDependency{filename: filepath.Base(path), digest: digest, importPath: importPath})
	}
	sort.Slice(deps, func(i, j int) bool {
		if deps[i].importPath != deps[j].importPath {
			return deps[i].importPath < deps[j].importPath
		}
		return deps[i].filename < deps[j].filename
	})
	return deps, nil
}

func (pkg *sourcePackage) dependenciesCurrent(data []byte) (bool, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "// modelgen: dependency=")
		if !ok {
			continue
		}
		current, err := pkg.dependencyCurrent(rest)
		if err != nil || !current {
			return current, err
		}
	}

	return true, nil
}

func (pkg *sourcePackage) dependencyCurrent(rest string) (bool, error) {
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return false, fmt.Errorf("invalid modelgen dependency")
	}
	name, err := strconv.Unquote(quoted)
	if err != nil || name == "" || filepath.Base(name) != name {
		return false, fmt.Errorf("invalid modelgen dependency path")
	}
	dir, rest, err := pkg.dependencyDir(rest[len(quoted):])
	if err != nil {
		return false, err
	}
	rest, ok := strings.CutPrefix(rest, " digest=")
	if !ok || len(rest) != 64 {
		return false, fmt.Errorf("invalid modelgen dependency digest")
	}
	path := filepath.Join(dir, name)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("verify dependency %s: %w", path, err)
	}
	digest, err := dependencyDigest(fset, file)
	if err != nil {
		return false, err
	}

	return digest == rest, nil
}

func (pkg *sourcePackage) dependencyDir(rest string) (string, string, error) {
	after, present := strings.CutPrefix(rest, " package=")
	if !present {
		return pkg.dir, rest, nil
	}
	quoted, err := strconv.QuotedPrefix(after)
	if err != nil {
		return "", "", fmt.Errorf("invalid modelgen dependency package")
	}
	importPath, err := strconv.Unquote(quoted)
	if err != nil || importPath == "" {
		return "", "", fmt.Errorf("invalid modelgen dependency package")
	}
	info, err := pkg.lookupPackage(importPath)
	if err != nil {
		return "", "", err
	}
	if info.Dir == "" || info.Error != nil && !strings.HasPrefix(info.Error.Err, "build constraints exclude all Go files in ") {
		return "", "", fmt.Errorf("cannot locate dependency package %q", importPath)
	}

	return info.Dir, after[len(quoted):], nil
}
