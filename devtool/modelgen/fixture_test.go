package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
)

type fileSnapshot struct {
	content string
	modTime time.Time
}

type platformVariant struct {
	platform string
	want     string
}

// app is a temp module with the framework replace already written.
type app struct {
	t        *testing.T
	dir      string
	selected string
}

func newApp(t *testing.T) *app {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{t: t, dir: t.TempDir()}
	a.file("go.mod", "module example.test\n\ngo 1.27\n\nrequire go.laravel.com v0.0.0\nreplace go.laravel.com => "+strconv.Quote(root)+"\n")
	return a
}

func openApp(t *testing.T, dir string) *app {
	t.Helper()
	return &app{t: t, dir: dir}
}

func (a *app) child(t *testing.T) *app {
	next := *a
	next.t = t
	return &next
}

func (a *app) model(name string) *app {
	next := *a
	next.selected = name
	return &next
}

func (a *app) file(name, content string) {
	a.t.Helper()
	path := filepath.Join(a.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (a *app) generate() {
	a.t.Helper()
	if err := a.tryGenerate(); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) check() {
	a.t.Helper()
	if err := a.tryCheck(); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) tryGenerate() error {
	a.t.Helper()
	return generate(a.dir, a.selected, false)
}

func (a *app) tryCheck() error {
	a.t.Helper()
	return generate(a.dir, a.selected, true)
}

// checkOutOfDate fails the check and leaves the module unchanged.
func (a *app) checkOutOfDate(parts ...string) {
	a.t.Helper()
	before := a.snapshot()
	err := a.tryCheck()
	a.requireError(err, append([]string{"out of date"}, parts...)...)
	a.unchanged(before)
}

func (a *app) onOS(goos string, fn func()) {
	a.t.Helper()
	a.withBuild(goos, nil, false, fn)
}

func (a *app) onTags(tags string, fn func()) {
	a.t.Helper()
	a.withBuild("", strings.Split(tags, ","), true, fn)
}

func (a *app) withBuild(goos string, tags []string, setTags bool, fn func()) {
	a.t.Helper()
	previousOS := build.Default.GOOS
	previousTags := append([]string(nil), build.Default.BuildTags...)
	if goos != "" {
		build.Default.GOOS = goos
	}
	if setTags {
		build.Default.BuildTags = append([]string(nil), tags...)
	}
	defer func() {
		build.Default.GOOS = previousOS
		build.Default.BuildTags = previousTags
	}()
	fn()
}

func (a *app) mapping(name string, typ reflect.Type) []mappedField {
	a.t.Helper()
	pkg, err := readPackage(a.dir)
	if err != nil {
		a.t.Fatal(err)
	}
	var model *sourceModel
	for i := range pkg.models {
		if pkg.models[i].name == name {
			model = &pkg.models[i]
			break
		}
	}
	if model == nil {
		a.t.Fatalf("model %s not found", name)
	}
	fields, err := pkg.mappedFields(model.spec.Type.(*ast.StructType), model.file, map[*ast.StructType]bool{}, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	var got, want []string
	for _, field := range fields {
		got = append(got, field.column)
	}
	for _, field := range db.Fields(typ) {
		want = append(want, field.Column)
	}
	if !reflect.DeepEqual(got, want) {
		a.t.Fatalf("mapped columns %v differ from db.Fields %v", got, want)
	}
	return fields
}

func (a *app) mustCompile(source string) {
	a.t.Helper()
	a.writeUse(source)
	goTest(a.t, a.dir, "")
}

func (a *app) mustNotCompile(source, diagnostic string) {
	a.t.Helper()
	a.writeUse(source)
	goTest(a.t, a.dir, diagnostic)
}

func (a *app) writeUse(source string) {
	a.t.Helper()
	if source == "" {
		return
	}
	a.file(useFilename(source), source)
}

func useFilename(source string) string {
	if strings.Contains(source, "func Test") {
		return "use_test.go"
	}
	for line := range strings.SplitSeq(source, "\n") {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "package "); ok && strings.HasSuffix(name, "_test") {
			return "use_test.go"
		}
	}
	return "use.go"
}

func goTest(t *testing.T, dir, diagnostic string) {
	t.Helper()
	cmd := exec.Command("go", "test", "-mod=mod", "-count=1", ".")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if diagnostic == "" {
		if err != nil {
			t.Fatalf("package does not compile: %v\n%s", err, output)
		}
		if len(output) > 0 {
			t.Logf("%s", output)
		}
		return
	}
	if err == nil || !strings.Contains(string(output), diagnostic) {
		t.Fatalf("expected compilation error containing %q, got %v:\n%s", diagnostic, err, output)
	}
}

func (a *app) output(name string, wants ...string) string {
	a.t.Helper()
	data := a.read(name)
	for _, want := range wants {
		if !strings.Contains(data, want) {
			a.t.Errorf("output does not contain %q:\n%s", want, data)
		}
	}
	return data
}

// columns reads the generated column list and compares it with db.Fields.
func (a *app) columns(name string, typ reflect.Type) {
	a.t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(a.dir, filepath.FromSlash(name)), nil, 0)
	if err != nil {
		a.t.Fatal(err)
	}
	var got []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if ok && len(call.Args) == 1 {
			if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
				column, err := strconv.Unquote(literal.Value)
				if err != nil {
					a.t.Fatal(err)
				}
				got = append(got, column)
			}
		}
		return true
	})
	var want []string
	for _, field := range db.Fields(typ) {
		want = append(want, field.Column)
	}
	if !reflect.DeepEqual(got, want) {
		a.t.Fatalf("generated columns %v differ from db.Fields %v", got, want)
	}
}

func (a *app) onlyGenerated(wants ...string) {
	a.t.Helper()
	files := a.generated()
	if len(files) != 1 {
		a.t.Fatalf("expected one generated file, got %v", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		a.t.Fatal(err)
	}
	for _, want := range wants {
		if !strings.Contains(string(data), want) {
			a.t.Errorf("output does not contain %q:\n%s", want, data)
		}
	}
}

func (a *app) generated() []string {
	a.t.Helper()
	files, err := filepath.Glob(filepath.Join(a.dir, "*"+generatedSuffix))
	if err != nil {
		a.t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

func (a *app) variants(cases []platformVariant) {
	a.t.Helper()
	for _, tc := range cases {
		a.onOS(tc.platform, func() { a.generate() })
	}
	files := a.generated()
	if len(files) != len(cases) {
		a.t.Fatalf("expected %d build variants, got %v", len(cases), files)
	}
	for _, tc := range cases {
		a.t.Run(tc.platform, func(t *testing.T) {
			sub := a.child(t)
			sub.onOS(tc.platform, func() {
				sub.check()
				active := 0
				var body string
				for _, file := range files {
					matches, err := build.Default.MatchFile(sub.dir, filepath.Base(file))
					if err != nil {
						t.Fatal(err)
					}
					if !matches {
						continue
					}
					active++
					data, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					body = string(data)
				}
				if active != 1 {
					t.Fatalf("expected one active generated file, got %d", active)
				}
				if tc.want != "" && !strings.Contains(body, tc.want) {
					t.Errorf("output lacks %s:\n%s", tc.want, body)
				}
				sub.build(tc.platform)
			})
		})
	}
}

func (a *app) build(platform string) {
	a.t.Helper()
	cmd := exec.Command("go", "build", "-mod=mod", ".")
	cmd.Dir = a.dir
	cmd.Env = append(os.Environ(), "GOOS="+platform, "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		a.t.Fatalf("%s: generated package does not build: %v\n%s", platform, err, output)
	}
}

func (a *app) requireError(err error, parts ...string) {
	a.t.Helper()
	if err == nil {
		a.t.Fatalf("expected an error containing %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			a.t.Fatalf("error %v does not contain %q", err, part)
		}
	}
}

func (a *app) read(name string) string {
	a.t.Helper()
	data, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(name)))
	if err != nil {
		a.t.Fatal(err)
	}
	return string(data)
}

func (a *app) absent(name string) {
	a.t.Helper()
	_, err := os.Stat(filepath.Join(a.dir, filepath.FromSlash(name)))
	if !os.IsNotExist(err) {
		a.t.Fatalf("%s still exists: %v", name, err)
	}
}

func (a *app) remove(name string) {
	a.t.Helper()
	if err := os.Remove(filepath.Join(a.dir, filepath.FromSlash(name))); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) snapshot() map[string]fileSnapshot {
	a.t.Helper()
	result := map[string]fileSnapshot{}
	err := filepath.WalkDir(a.dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(a.dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		result[rel] = fileSnapshot{string(data), info.ModTime()}
		return nil
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return result
}

func (a *app) unchanged(before map[string]fileSnapshot) {
	a.t.Helper()
	after := a.snapshot()
	if !reflect.DeepEqual(before, after) {
		a.t.Fatalf("files changed:\nbefore: %#v\nafter: %#v", before, after)
	}
}
