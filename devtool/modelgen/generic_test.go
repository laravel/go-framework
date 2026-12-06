package main

import (
	"reflect"
	"testing"
)

type parityGeneric[A, B any] struct {
	Value  A
	Other  *B
	Check  func(A) bool
	Stream chan B
}

type parityGenericModel struct {
	ID int64
	parityGeneric[int64, string]
	Total parityGeneric[int64, string] `db:",embed"`
}

func TestGenericEmbeddedAndFlattenedFields(t *testing.T) {
	app := newApp(t)
	app.file("models.go", readFixture(t, "fixtures/generic_model.go"))
	app.mapping("Post", reflect.TypeFor[parityGenericModel]())
	app.generate()
	app.output("post.gen.go", "NumericField[Post, int64]", "NullableField[Post, string]", `"total_value"`)
	app.mustCompile("")
}
