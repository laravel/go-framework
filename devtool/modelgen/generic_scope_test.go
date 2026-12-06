package main

import (
	"reflect"
	"testing"
	"time"
)

type scopeBox[T any] struct{ Value T }
type scopeList[T any] struct{ Items T }
type scopeRecord[T any] struct{ Record T }
type scopeModel struct {
	ID int64
	scopeBox[*time.Time]
	scopeList[[]time.Time]
	scopeRecord[struct {
		hidden int
		Stamp  time.Time
	}]
}

func TestGenericArgumentBuildVariants(t *testing.T) {
	app := newApp(t)
	app.file("models.go", "package example\ntype Box[T any] struct { Value T }\n//laravel:model\ntype Post struct { ID int64; Box[Score] }\n")
	app.file("score_linux.go", "//go:build linux\n\npackage example\ntype Score int64\n")
	app.file("score_windows.go", "//go:build windows\n\npackage example\ntype Score string\n")
	app.variants([]platformVariant{
		{"linux", "NumericField[Post, Score]"},
		{"windows", "StringField[Post, Score]"},
	})
}

func TestGenericAliasBuildVariants(t *testing.T) {
	app := newApp(t)
	app.file("models.go", "package example\ntype Linux[T any] struct { L T }\ntype Windows[T any] struct { W T }\n//laravel:model\ntype Post struct { ID int64; Alias[int64] }\n")
	app.file("alias_linux.go", "//go:build linux\n\npackage example\ntype Alias[T any] = Linux[T]\n")
	app.file("alias_windows.go", "//go:build windows\n\npackage example\ntype Alias[T any] = Windows[T]\n")
	app.variants([]platformVariant{
		{"linux", `"l"`},
		{"windows", `"w"`},
	})
}

const scopeModelSource = `package genericscope
import "time"
//laravel:model
type Post struct { ID int64; scopeBox[*time.Time]; scopeList[[]time.Time]; scopeRecord[struct { hidden int; Stamp time.Time }] }
`

const scopeUse = `package genericscope
import "time"
func query() { PostFields.Value.Eq(time.Now()); PostFields.Items.Eq([]time.Time{}); PostFields.Record.Eq(struct { hidden int; Stamp time.Time }{}) }
`

func TestGenericArgumentsUseModelFileImports(t *testing.T) {
	app := newApp(t)
	app.file("base.go", "package genericscope\ntype scopeBox[T any] struct { Value T }\ntype scopeList[T any] struct { Items T }\ntype scopeRecord[T any] struct { Record T }\n")
	app.file("models.go", scopeModelSource)
	app.mapping("Post", reflect.TypeFor[scopeModel]())
	app.generate()
	app.mustCompile(scopeUse)
}
