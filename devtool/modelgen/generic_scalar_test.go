package main

import (
	"reflect"
	"testing"
)

type Count[T any] int64
type Status[T any] string
type CountAlias[T any] = Count[T]
type parityScalarModel struct {
	ID int64
	Count[string]
	Status    Status[bool]
	Forwarded CountAlias[string]
}

const scalarModel = `package genericscalar
type Count[T any] int64
type Status[T any] string
type CountAlias[T any] = Count[T]
//laravel:model
type Post struct {
	ID int64
	Count[string]
	Status Status[bool]
	Forwarded CountAlias[string]
}
`

const scalarUse = `package genericscalar
func query() {
	PostFields.Count.Ge(10)
	PostFields.Status.Like("open%", false)
	PostFields.Forwarded.Ge(10)
}
`

func TestGenericScalarFieldsMatchDBAndCompile(t *testing.T) {
	app := newApp(t)
	app.file("models.go", scalarModel)
	app.mapping("Post", reflect.TypeFor[parityScalarModel]())
	app.generate()
	app.mustCompile(scalarUse)
}
