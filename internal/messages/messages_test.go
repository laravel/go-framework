package messages_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.laravel.com/internal/messages"
)

var viewCall = regexp.MustCompile(`\(?\b__ "([^"]+)"|\btransChoice \S+ "[^"]+" "([^"]+)"`)

// TestTheListsHoldTheTextThatTheFrameworkTranslates finds every text that the
// framework's code and views translate, so lang:publish can't miss one.
func TestTheListsHoldTheTextThatTheFrameworkTranslates(t *testing.T) {
	var texts, plurals []string
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir() && (entry.Name() == "docs" || entry.Name() == "testdata"):
			return filepath.SkipDir
		case strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			inCode(file, &texts, &plurals)
		case strings.HasSuffix(path, ".html"):
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range viewCall.FindAllStringSubmatch(string(source), -1) {
				if match[1] != "" {
					texts = append(texts, match[1])
				} else {
					plurals = append(plurals, match[2])
				}
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, list := range []struct {
		name          string
		found, listed []string
	}{{"Texts", texts, messages.Texts}, {"Plurals", plurals, messages.Plurals}} {
		slices.Sort(list.found)
		if found := slices.Compact(list.found); !slices.Equal(found, list.listed) {
			t.Errorf("the framework translates\n%q\nbut messages.%s lists\n%q", found, list.name, list.listed)
		}
	}
}

// inCode collects the text of the file's calls that translate a string, or a
// constant of the file.
func inCode(file *ast.File, texts, plurals *[]string) {
	constants := map[string]ast.Expr{}
	ast.Inspect(file, func(node ast.Node) bool {
		if spec, ok := node.(*ast.ValueSpec); ok {
			for i, name := range spec.Names {
				if i < len(spec.Values) {
					constants[name.Name] = spec.Values[i]
				}
			}
		}

		return true
	})

	collect := func(arg ast.Expr, into *[]string) {
		if name, ok := arg.(*ast.Ident); ok {
			arg = constants[name.Name]
		}
		if literal, ok := arg.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			text, _ := strconv.Unquote(literal.Value)
			*into = append(*into, text)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		function, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		from, ok := function.X.(*ast.Ident)
		if !ok || from.Name != "lang" && from.Name != "translations" {
			return true
		}
		switch function.Sel.Name {
		case "Get", "Text":
			collect(call.Args[1], texts)
		case "Choice":
			collect(call.Args[3], plurals)
		}

		return true
	})
}
