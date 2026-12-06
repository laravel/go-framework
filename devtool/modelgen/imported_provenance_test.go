package main

import "testing"

func TestInactiveImportedPackageProvenance(t *testing.T) {
	app := newApp(t)
	app.file("common.go", "package example\n")
	app.file("post_windows.go", "package example\nimport \"example.test/details\"\n//laravel:model\ntype Post struct { ID int; details.Details }\n")
	app.file("details/details_windows.go", "package details\ntype Details struct { Value int }\n")
	app.onOS("windows", func() { app.generate() })
	app.onOS("linux", func() { app.check() })
}
