package main

import "testing"

func TestCommittedGeneratedConsumer(t *testing.T) {
	app := openApp(t, "testdata/consumer")
	before := app.snapshot()
	if _, ok := before["post.gen.go"]; !ok {
		t.Fatal("committed post.gen.go is missing")
	}
	goTest(t, app.dir, "")
	app.unchanged(before)
	app.check()
	app.unchanged(before)
}
