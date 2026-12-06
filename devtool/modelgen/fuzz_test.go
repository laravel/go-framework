package main

import (
	"bytes"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func FuzzDBColumn(f *testing.F) {
	for _, tag := range []string{`db:"name,embed"`, `db:"-"`, `model:"belongs_to"`, `db:"unterminated`, ""} {
		f.Add(tag)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		field := &ast.Field{Tag: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(tag)}}
		column, relationship, err := dbColumn(field)
		if err != nil {
			t.Fatal(err)
		}
		wantColumn := reflect.StructTag(tag).Get("db")
		_, wantRelationship := reflect.StructTag(tag).Lookup("model")
		if column != wantColumn || relationship != wantRelationship {
			t.Fatalf("tag %q: got %q, %v", tag, column, relationship)
		}
	})
}

func FuzzNestedImportedType(f *testing.F) {
	for _, expression := range []string{"map[string][]*Value", "struct { Field []Value }", "interface { Method(*Value) error }", "[Size]Value", "map["} {
		f.Add(expression)
	}
	f.Fuzz(func(t *testing.T, expression string) {
		expr, err := parser.ParseExpr(expression)
		if err != nil {
			return
		}
		qualified, err := qualifyImportedType(expr, "foreign")
		if err != nil {
			return
		}
		var out bytes.Buffer
		if err := format.Node(&out, token.NewFileSet(), qualified); err != nil {
			t.Fatalf("format qualified expression: %v", err)
		}
		if _, err := parser.ParseExpr(out.String()); err != nil {
			t.Fatalf("qualified expression %q is invalid: %v", out.String(), err)
		}
	})
}

func FuzzSourceConstraint(f *testing.F) {
	for _, expr := range []string{"linux && amd64", "windows || darwin", "!", "", "(linux"} {
		f.Add(expr)
	}
	f.Fuzz(func(t *testing.T, expr string) {
		if strings.ContainsAny(expr, "\r\n") {
			return
		}
		file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "//go:build "+expr+"\n\npackage example\n", parser.ParseComments)
		if err != nil {
			return
		}
		got, err := sourceConstraint(file, "fixture.go")
		if err == nil && got != "" {
			if _, err := constraint.Parse("//go:build " + got); err != nil {
				t.Fatalf("returned invalid constraint %q: %v", got, err)
			}
		}
	})
}

func FuzzDependencyMetadata(f *testing.F) {
	for _, metadata := range []string{`"missing.go" digest=abc`, `../file`, `"" digest=`, `"missing.go" digest=` + strings.Repeat("0", 64)} {
		f.Add(metadata)
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, metadata string) {
		// Imported packages are covered by integration tests; avoid external lookups here.
		if strings.Contains(metadata, " package=") {
			return
		}
		pkg := &sourcePackage{dir: dir}
		_, _ = pkg.dependencyCurrent(metadata)
	})
}

func FuzzGeneratedProvenance(f *testing.F) {
	for _, metadata := range []string{
		`// modelgen: source="models.go" model="Post"`,
		`// modelgen: source="../models.go" model="Post"`,
		`// modelgen: source="models.go" model=""`,
		`// modelgen: source=`,
		"",
	} {
		f.Add(metadata)
	}
	f.Fuzz(func(t *testing.T, metadata string) {
		source, model, ok, err := generatedProvenance([]byte(generatedHeader + "\n" + metadata + "\n"))
		if err == nil && ok {
			if source == "" || filepath.Base(source) != source || !token.IsIdentifier(model) {
				t.Fatalf("invalid accepted provenance: %q %q", source, model)
			}
		}
	})
}
