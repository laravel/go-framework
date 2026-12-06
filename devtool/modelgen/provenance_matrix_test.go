package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestActiveDependencyProvenanceMatrix(t *testing.T) {
	for _, imported := range []bool{false, true} {
		for _, change := range []string{"changed", "missing", "malformed"} {
			scope := "local"
			if imported {
				scope = "imported"
			}
			t.Run(scope+"/"+change, func(t *testing.T) {
				app := newApp(t)
				depDir, depPackage := "", "example"
				model := "package example\n//laravel:model\ntype Post struct { Details }\n"
				if imported {
					depDir, depPackage = "details", "details"
					model = "package example\nimport \"example.test/details\"\n//laravel:model\ntype Post struct { details.Details }\n"
				}
				app.file("post.go", model)
				details := filepath.Join(depDir, "details.go")
				app.file(details, "package "+depPackage+"\ntype Details struct { Old int }\n")
				app.generate()
				switch change {
				case "changed":
					app.file(details, "package "+depPackage+"\ntype Details struct { New string }\n")
				case "missing":
					app.remove(details)
				default:
					app.file(details, "package "+depPackage+"\ntype Details struct {\n")
				}
				before := app.snapshot()
				checkErr := app.tryCheck()
				app.requireError(checkErr)
				if change == "missing" {
					want := "field Details"
					if imported {
						want = "import details"
					}
					app.requireError(checkErr, "post.go", want)
				}
				app.unchanged(before)
				err := app.tryGenerate()
				if change == "malformed" || change == "missing" {
					app.requireError(err)
					app.unchanged(before)
					if change == "missing" {
						app.file(details, "package "+depPackage+"\ntype Details struct { Old int }\n")
						app.check()
						app.mustCompile("package example\nfunc use() { PostFields.Old.Eq(1) }\n")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				app.mustCompile("package example\nfunc use() { PostFields.New.Eq(\"value\") }\n")
				app.check()
			})
		}
	}
}

func TestInactiveDependencyProvenanceMatrix(t *testing.T) {
	for _, imported := range []bool{false, true} {
		for _, change := range []string{"changed", "missing", "malformed"} {
			scope := "local"
			if imported {
				scope = "imported"
			}
			t.Run(scope+"/"+change, func(t *testing.T) {
				app := newApp(t)
				app.file("common.go", "package example\n")
				depDir := ""
				model := "package example\n//laravel:model\ntype Post struct { Details }\n"
				depPackage := "example"
				if imported {
					depDir = "details"
					depPackage = "details"
					app.file("details/common.go", "package details\n")
					model = "package example\nimport \"example.test/details\"\n//laravel:model\ntype Post struct { details.Details }\n"
				}
				app.file("post_windows.go", "//go:build windows\n\n"+model)
				depName := filepath.Join(depDir, "details_windows.go")
				app.file(depName, "//go:build windows\n\npackage "+depPackage+"\ntype Details struct { Value int }\n")
				app.onOS("windows", func() { app.generate() })
				files := app.generated()
				if len(files) != 1 {
					t.Fatalf("expected one inactive variant, got %v", files)
				}
				switch change {
				case "changed":
					app.file(depName, "//go:build windows\n\npackage "+depPackage+"\ntype Details struct { Value string }\n")
				case "missing":
					app.remove(depName)
				case "malformed":
					app.file(depName, "package "+depPackage+"\ntype Details struct {\n")
				}
				app.onOS("linux", func() {
					before := app.snapshot()
					err := app.tryCheck()
					app.requireError(err)
					if change != "malformed" {
						app.requireError(err, "out of date")
					}
					app.unchanged(before)
					err = app.tryGenerate()
					if change == "malformed" {
						app.requireError(err)
						app.unchanged(before)
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if _, statErr := os.Stat(files[0]); !os.IsNotExist(statErr) {
						t.Fatalf("obsolete output remains: %v", statErr)
					}
					if imported {
						after := app.snapshot()
						for name, snap := range before {
							if strings.HasPrefix(name, "details/") && !reflect.DeepEqual(after[name], snap) {
								t.Fatalf("imported dependency %s changed", name)
							}
						}
					}
				})
			})
		}
	}
}
