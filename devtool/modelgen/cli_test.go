package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIContract(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "modelgen")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build modelgen: %v\n%s", err, output)
	}
	app := newApp(t)
	app.file("models.go", "package example\n//laravel:model\ntype Post struct { ID int }\n//laravel:model\ntype User struct { ID int }\n")
	app.file("extra.go", "//go:build premium\n\npackage example\n//laravel:model\ntype Extra struct { ID int }\n")
	run := func(want int, contains string, args ...string) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			exit, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		if code != want || !strings.Contains(stderr.String(), contains) {
			t.Fatalf("%v: exit %d, stderr %q; want exit %d and %q", args, code, stderr.String(), want, contains)
		}
	}
	before := app.snapshot()
	run(1, "out of date", "-dir", app.dir, "-check")
	app.unchanged(before)
	run(0, "", "-dir", app.dir, "-model", "Post")
	files := app.snapshot()
	if _, ok := files["post.gen.go"]; !ok {
		t.Fatal("selected model output missing")
	}
	if _, ok := files["user.gen.go"]; ok {
		t.Fatal("selected generation created another model")
	}
	run(0, "", "-dir", app.dir, "-model", "Post", "-check")
	app.unchanged(files)
	run(0, "", "-dir", app.dir, "-tags", "premium")
	files = app.snapshot()
	found := false
	for name := range files {
		if strings.HasPrefix(name, "extra") && strings.HasSuffix(name, ".gen.go") {
			found = true
		}
	}
	if !found {
		t.Fatal("tagged model output missing")
	}
	run(0, "", "-dir", app.dir, "-tags", "premium", "-check")
	app.unchanged(files)
	run(1, "Missing", "-dir", app.dir, "-model", "Missing")
	run(2, "unexpected arguments", "unexpected")
	run(2, "flag provided but not defined", "-unknown")
	app.unchanged(files)
}
