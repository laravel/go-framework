package main

import (
	"reflect"
	"testing"

	"go.laravel.com/devtool/modelgen/testdata/embedded"
)

type importedParityModel struct {
	embedded.Base
	embedded.WithNested
	embedded.Generic[int64]
	Price  embedded.Money `db:",embed"`
	Rating embedded.Score
}

type importedInterfaceParityModel struct {
	embedded.WithPrivateInterface
}

type importedAnonymousInterfaceParityModel struct {
	*embedded.WithAnonymousInterface
}

type importedNestedPointerParityModel struct {
	*embedded.WithPointerEmbedding
}

type importedShadowedParityModel struct {
	embedded.Shadowed
}

const importedEmbedUse = `package example
import "example.test/embedded"
func useFields() {
	PostFields.ID.Eq(int64(1))
	PostFields.Score.Ge(embedded.Score(2))
	PostFields.PriceAmount.Ge(embedded.Score(3))
	PostFields.PriceCurrency.Eq("USD")
	PostFields.Rating.Ge(embedded.Score(4))
	PostFields.Value.Ge(int64(5))
}
`

func TestImportedNamedInterfaceWithPrivateMethod(t *testing.T) {
	app := newApp(t)
	app.file("embedded/embedded.go", readFixture(t, "embedded/embedded.go"))
	app.file("model.go", "package example\nimport \"example.test/embedded\"\n//laravel:model\ntype Post struct { embedded.WithPrivateInterface }\n")
	app.mapping("Post", reflect.TypeFor[importedInterfaceParityModel]())
	app.generate()
	app.mustCompile("package example\nfunc query(p Post) { PostFields.Value.Eq(p.Value) }\n")
}

func TestImportedEmbeddedMappingsMatchDBFields(t *testing.T) {
	app := newApp(t)
	app.file("embedded/embedded.go", readFixture(t, "embedded/embedded.go"))
	app.file("model.go", readFixture(t, "fixtures/imports_embed.go"))
	app.mapping("Post", reflect.TypeFor[importedParityModel]())
	app.generate()
	app.output("post.gen.go", "NumericField[Post, modelgenexternal.Score]", "NumericField[Post, embedded.Score]")
	app.mustCompile(importedEmbedUse)
}

func TestImportedAnonymousInterfaceWithPrivateMethod(t *testing.T) {
	app := newApp(t)
	app.file("embedded/types.go", readFixture(t, "embedded/embedded.go"))
	app.file("model.go", "package example\nimport \"example.test/embedded\"\n//laravel:model\ntype Post struct { *embedded.WithAnonymousInterface }\n")
	app.mapping("Post", reflect.TypeFor[importedAnonymousInterfaceParityModel]())
	app.generate()
	app.mustCompile("package example\nfunc query(p Post) { PostFields.Value.Eq(p.Value); PostFields.Data.Eq(p.Data) }\n")
}

const nestedPointerUse = `package example
import "testing"
func TestInitialization(t *testing.T) {
	_ = PostFields.Value
	_ = PostFields.Data
	_ = func(p Post) {
		PostFields.Value.Eq(p.Value)
		PostFields.Data.Eq(p.Data)
		PostFields.Count.Ge(p.Count)
		PostFields.Label.Eq(p.Label)
		PostFields.Ready.IsTrue()
		PostFields.Optional.IsNotNull()
		PostFields.Optional.Eq(*p.Optional)
		PostFields.NamedOptional.Eq(*p.NamedOptional)
	}
}
`

func TestImportedNestedPointerEmbedding(t *testing.T) {
	app := newApp(t)
	app.file("embedded/types.go", readFixture(t, "embedded/embedded.go"))
	app.file("model.go", "package example\nimport \"example.test/embedded\"\n//laravel:model\ntype Post struct { *embedded.WithPointerEmbedding }\n")
	app.mapping("Post", reflect.TypeFor[importedNestedPointerParityModel]())
	app.generate()
	app.check()
	app.mustCompile(nestedPointerUse)
	app.mustNotCompile("package example\nfunc invalid() { PostFields.Count.Ge(\"wrong\") }\n", "cannot use")
}

const shadowedMethod = `package example
import "example.test/embedded"
var _ func() int = embedded.Shadowed{}.Value
`

const shadowedInaccessible = `package example
import "example.test/embedded"
var _ = embedded.Shadowed{}.shadowedPrivate.Value
`

func TestImportedCarrierRejectsMethodShadowing(t *testing.T) {
	app := newApp(t)
	app.file("embedded/types.go", readFixture(t, "embedded/embedded.go"))
	app.file("model.go", "package example\nimport \"example.test/embedded\"\n//laravel:model\ntype Post struct { embedded.Shadowed }\n")
	app.mapping("Post", reflect.TypeFor[importedShadowedParityModel]())
	app.requireError(app.tryGenerate(), "imported anonymous interface method")
	app.mustCompile(shadowedMethod)
	app.mustNotCompile(shadowedInaccessible, "cannot refer to unexported field")
}

const foreignModel = "package example\nimport (\"example.test/embedded\"; \"example.test/foreign\")\n//laravel:model\ntype Post struct { *embedded.Base }\n//laravel:model\ntype Direct struct { Value foreign.Pointer }\ntype privateDetails struct { Value foreign.Pointer }\n//laravel:model\ntype Flatten struct { Details privateDetails `db:\",embed\"` }\n//laravel:model\ntype Promoted struct { privateDetails }\n"

const foreignUse = `package example
import "testing"
func TestFields(t *testing.T) {
	PostFields.Value.IsNotNull()
	DirectFields.Value.IsNotNull()
	FlattenFields.DetailsValue.IsNotNull()
	PromotedFields.Value.IsNotNull()
	_ = func(p Post) { PostFields.Value.Eq(*p.Value) }
	_ = func(p Direct) { DirectFields.Value.Eq(*p.Value) }
	_ = func(p Flatten) { FlattenFields.DetailsValue.Eq(*p.Details.Value) }
	_ = func(p Promoted) { PromotedFields.Value.Eq(*p.Value) }
}
`

func TestImportedPointerToForeignPrivateType(t *testing.T) {
	app := newApp(t)
	app.file("foreign/types.go", "package foreign\ntype hidden int64\ntype Pointer *hidden\n")
	app.file("embedded/types.go", "package embedded\nimport \"example.test/foreign\"\ntype Base struct { Value foreign.Pointer }\n")
	app.file("model.go", foreignModel)
	app.mapping("Post", reflect.TypeFor[struct{ Value *int64 }]())
	app.mapping("Direct", reflect.TypeFor[struct{ Value *int64 }]())
	app.mapping("Flatten", reflect.TypeFor[struct {
		Details struct{ Value *int64 } `db:",embed"`
	}]())
	app.mapping("Promoted", reflect.TypeFor[struct{ Value *int64 }]())
	app.generate()
	app.check()
	app.mustCompile(foreignUse)
}

func TestGeneratedImportedAnonymousInterfaceRejectsWrongPackage(t *testing.T) {
	app := newApp(t)
	app.file("embedded/types.go", "package embedded\ntype Base struct { Value interface { private() } }\n")
	app.file("model.go", `package example
import "example.test/embedded"
//laravel:model
type Post struct { *embedded.Base }
//laravel:model
type User struct { ID int64 }
func query(p Post) { PostFields.Value.Eq(p.Value) }
`)
	app.generate()
	app.mustCompile("")
	for _, tc := range []struct{ name, source, diagnostic string }{
		{"private method from wrong package", "package example\nfunc invalid(v interface { private() }) { PostFields.Value.Eq(v) }\n", "cannot use v"},
		{"wrong model owner", "package example\nimport \"go.laravel.com/model\"\nfunc invalid(p Post) { model.Query[User]().WhereExpr(PostFields.Value.Eq(p.Value)) }\n", "cannot use"},
		{"wrong scalar", "package example\nfunc invalid() { PostFields.Value.Eq(42) }\n", "cannot use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app.child(t).mustNotCompile(tc.source, tc.diagnostic)
		})
	}
}

func TestImportUsesDeclaredPackageName(t *testing.T) {
	app := newApp(t)
	app.file("suffix/types.go", "package actual\n\ntype Count int64\ntype Base struct { Label string }\n")
	app.file("model.go", `package example
import "example.test/suffix"
//laravel:model
type Post struct {
	ID int64
	actual.Base
	Count actual.Count
}
`)
	app.file("post.gen.go", generatedHeader+"\n\nthis stale source cannot compile\n")
	app.generate()
	app.output("post.gen.go", `actual "example.test/suffix"`, "StringField[Post, string]", "NumericField[Post, actual.Count]")
	app.check()
	app.mustCompile("")
}

func TestImportMetadataUsesBuildConstraint(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*app)
		want []string
	}{
		{
			name: "GOOS",
			run: func(app *app) {
				app.file("suffix/types_linux.go", "package linuxname\n\ntype Count int64\n")
				app.file("suffix/types_darwin.go", "package darwinname\n\ntype Count string\n")
				app.file("post_linux.go", "package example\nimport \"example.test/suffix\"\n//laravel:model\ntype Post struct { ID int64; Count linuxname.Count }\n")
				app.onOS("linux", func() { app.generate() })
			},
			want: []string{"NumericField[Post, linuxname.Count]"},
		},
		{
			name: "build tag",
			run: func(app *app) {
				app.file("suffix/special.go", "//go:build special\n\npackage custom\n\ntype Count int64\n")
				app.file("post.go", "package example\nimport \"example.test/suffix\"\n//laravel:model\ntype Post struct { ID int64; Count custom.Count }\n")
				app.onTags("special", func() { app.generate() })
			},
			want: []string{"NumericField[Post, custom.Count]", "//go:build special"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp(t)
			tc.run(app)
			app.onlyGenerated(tc.want...)
		})
	}
}
