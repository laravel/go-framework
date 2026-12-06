package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoBuildLineWinsOverPlusBuild(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "post.go", "//go:build special\n// +build legacy\n\npackage example\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sourceConstraint(file, "post.go")
	if err != nil || got != "special" {
		t.Fatalf("constraint = %q (%v)", got, err)
	}
}

func TestGoBuildIgnoresFilenameSuffix(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "post_linux_amd64.go",
		"//go:build special || extra\n\npackage example\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sourceConstraint(file, "post_linux_amd64.go")
	if err != nil || got != "special || extra" {
		t.Fatalf("constraint = %q (%v)", got, err)
	}
	file, err = parser.ParseFile(token.NewFileSet(), "post_linux.go", "package example\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got, err = sourceConstraint(file, "post_linux.go")
	if err != nil || got != "" {
		t.Fatalf("filename suffix became a constraint: %q (%v)", got, err)
	}
}

func TestBuildConstrainedModelsKeepSeparateOutput(t *testing.T) {
	app := newApp(t)
	app.file("common.go", "package example\n")
	app.file("post_linux.go", "//go:build linux\n\npackage example\n//laravel:model\ntype Post struct { ID int; Linux string }\n")
	app.file("post_darwin.go", "//go:build darwin\n\npackage example\n//laravel:model\ntype Post struct { ID int; Darwin string }\n")
	app.variants([]platformVariant{
		{"linux", "//go:build linux"},
		{"darwin", "//go:build darwin"},
	})
}

func TestSelectedModelRemovesObsoleteOutput(t *testing.T) {
	app := newApp(t)
	app.onOS("linux", func() {
		app.file("models.go", "package example\n//laravel:model\ntype Post struct { ID int }\n//laravel:model\ntype User struct { ID int }\n")
		app.generate()
		before := app.read("user.gen.go")
		app.file("models.go", "//go:build linux\n\npackage example\n//laravel:model\ntype Post struct { ID int }\n//laravel:model\ntype User struct { ID int }\n")
		app.model("Post").checkOutOfDate("post.gen.go")
		app.model("Post").generate()
		app.absent("post.gen.go")
		if app.read("user.gen.go") != before {
			t.Fatal("another model's output changed")
		}
		app.model("Post").check()
	})
}

func TestSelectedModelPreservesInactiveVariant(t *testing.T) {
	app := newApp(t)
	app.file("common.go", "package example\n")
	app.file("post_linux.go", "//go:build linux\n\npackage example\n//laravel:model\ntype Post struct { Linux int }\n")
	app.file("post_windows.go", "//go:build windows\n\npackage example\n//laravel:model\ntype Post struct { Windows int }\n")
	for _, platform := range []string{"windows", "linux"} {
		app.onOS(platform, func() { app.model("Post").generate() })
	}
	if files := app.generated(); len(files) != 2 {
		t.Fatalf("expected both variants, got %v", files)
	}
	app.onOS("linux", func() { app.model("Post").check() })
}

func TestExplicitBuildConstraintIsCopied(t *testing.T) {
	app := newApp(t)
	app.file("common.go", "package example\n")
	app.file("post.go", "//go:build special\n\npackage example\n//laravel:model\ntype Post struct { ID int }\n")
	app.onTags("special", func() { app.generate() })
	app.onlyGenerated("//go:build special")
	app.check()
}

func TestEmbeddedTypesConstrainGeneratedFields(t *testing.T) {
	app := newApp(t)
	app.file("post.go", "package example\n//laravel:model\ntype Post struct { ID int; Details }\n")
	app.file("details_linux.go", "//go:build linux\n\npackage example\ntype Details struct { Linux string }\n")
	app.file("details_darwin.go", "//go:build darwin\n\npackage example\ntype Details struct { Darwin string }\n")
	app.variants([]platformVariant{
		{"linux", "Linux laravelmodel."},
		{"darwin", "Darwin laravelmodel."},
	})
}

func TestRenamedModelWithUnrelatedInactiveFiles(t *testing.T) {
	app := newApp(t)
	app.onOS("linux", func() {
		app.file("post.go", "package example\n//laravel:model\ntype Post struct { ID int }\n")
		app.file("other_windows.go", "package example\ntype Other struct { Value string }\n")
		app.generate()
		app.file("post.go", "package example\n//laravel:model\ntype Article struct { ID int }\n")
		app.checkOutOfDate()
		app.generate()
		app.absent("post.gen.go")
		if _, err := os.Stat(filepath.Join(app.dir, "article.gen.go")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestObsoleteOutputWithInactiveModels(t *testing.T) {
	app := newApp(t)
	app.onOS("linux", func() {
		app.file("models.go", "package example\n//laravel:model\ntype Post struct { ID int }\n//laravel:model\ntype Retained struct { ID int }\n")
		app.generate()
		app.file("models.go", "package example\n")
		app.file("models_windows.go", "//go:build windows\n\npackage example\n//laravel:model\ntype Retained struct { ID int }\n")
		app.generate()
		app.absent("post.gen.go")
		app.absent("retained.gen.go")
	})
	app.onOS("windows", func() { app.generate() })
	files, err := filepath.Glob(filepath.Join(app.dir, "retained_*.gen.go"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected output for the moved declaration, got %v (%v)", files, err)
	}
}

func TestMalformedInactiveSourcePreventsUnverifiableRemoval(t *testing.T) {
	app := newApp(t)
	app.onOS("linux", func() {
		app.file("models.go", "package example\n//laravel:model\ntype Post struct { ID int }\n")
		app.generate()
		app.file("models.go", "package example\n")
		app.file("models_windows.go", "package example\nthis is not valid Go\n")
		before := app.snapshot()
		app.requireError(app.tryGenerate())
		app.unchanged(before)
		if _, err := os.Stat(filepath.Join(app.dir, "post.gen.go")); err != nil {
			t.Fatalf("unverifiable output was removed: %v", err)
		}
	})
}

func TestDeletedVariantOutputIsObsolete(t *testing.T) {
	for _, tc := range []struct {
		name, breakFile, breakSrc, provenance, survivor string
		files                                           []struct{ name, content string }
		platforms                                       []string
	}{
		{
			name:      "inactive model",
			platforms: []string{"windows"},
			files: []struct{ name, content string }{
				{"common.go", "package example\n"},
				{"post_windows.go", "package example\n//laravel:model\ntype Post struct { ID int }\n"},
			},
			breakFile: "post_windows.go",
			breakSrc:  "package example\n",
		},
		{
			name:      "model variant",
			platforms: []string{"windows", "linux"},
			files: []struct{ name, content string }{
				{"common.go", "package example\n"},
				{"post_windows.go", "//go:build windows\n\npackage example\n//laravel:model\ntype Post struct { ID int; Windows bool }\n"},
				{"post_linux.go", "//go:build linux\n\npackage example\n//laravel:model\ntype Post struct { ID int; Linux bool }\n"},
			},
			breakFile: "post_windows.go",
			breakSrc:  "package example\n",
			survivor:  "//go:build linux",
		},
		{
			name:      "embedded variant",
			platforms: []string{"windows", "linux"},
			files: []struct{ name, content string }{
				{"post.go", "package example\n//laravel:model\ntype Post struct { ID int; Details }\n"},
				{"details_linux.go", "//go:build linux\n\npackage example\ntype Details struct { Linux string }\n"},
				{"details_windows.go", "//go:build windows\n\npackage example\ntype Details struct { Windows string }\n"},
			},
			breakFile: "details_windows.go",
			breakSrc:  "package example\n",
			survivor:  "//go:build linux",
		},
		{
			name:      "imported embedded variant",
			platforms: []string{"windows", "linux"},
			files: []struct{ name, content string }{
				{"post.go", "package example\nimport \"example.test/details\"\n//laravel:model\ntype Post struct { ID int; details.Details }\n"},
				{"details/details_linux.go", "//go:build linux\n\npackage details\ntype Details struct { Linux string }\n"},
				{"details/details_windows.go", "//go:build windows\n\npackage details\ntype Details struct { Windows string }\n"},
			},
			breakFile:  "details/details_windows.go",
			breakSrc:   "package details\n",
			provenance: `package="example.test/details"`,
			survivor:   "//go:build linux",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp(t)
			for _, file := range tc.files {
				app.file(file.name, file.content)
			}
			for _, platform := range tc.platforms {
				app.onOS(platform, func() { app.generate() })
			}
			if tc.provenance != "" {
				for _, file := range app.generated() {
					data, err := os.ReadFile(file)
					if err != nil || !strings.Contains(string(data), tc.provenance) || strings.Contains(string(data), app.dir) {
						t.Fatalf("dependency provenance isn't portable: %s (%v)", data, err)
					}
				}
			}
			app.file(tc.breakFile, tc.breakSrc)
			app.onOS("linux", func() { app.checkOutOfDate() })
			app.onOS("linux", func() { app.generate() })
			if tc.survivor == "" {
				if files := app.generated(); len(files) != 0 {
					t.Fatalf("obsolete output remains: %v", files)
				}
				return
			}
			app.onlyGenerated(tc.survivor)
		})
	}
}

func TestInactiveDependencyIgnoresFunctionBodyChanges(t *testing.T) {
	app := newApp(t)
	app.file("post.go", "package example\n//laravel:model\ntype Post struct { ID int; Details }\n")
	app.file("details_linux.go", "//go:build linux\n\npackage example\ntype Details struct { Value int }\n")
	app.file("details_windows.go", "//go:build windows\n\npackage example\ntype Details struct { Value int }\nfunc other() int { return 1 }\n")
	for _, platform := range []string{"windows", "linux"} {
		app.onOS(platform, func() { app.generate() })
	}
	app.file("details_windows.go", "//go:build windows\n\npackage example\ntype Details struct { Value int }\nfunc other() int { return 2 }\n")
	app.onOS("linux", func() { app.check() })
}
