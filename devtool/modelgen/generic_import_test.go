package main

import (
	"reflect"
	"testing"
	"time"

	"go.laravel.com/devtool/modelgen/testdata/embedded"
)

type parityScore int64

const parityArrayLength = 2

type importedGenericModel struct {
	ID int64
	embedded.GenericAlias[parityScore]
	embedded.Payload[[]time.Time]
	embedded.More[embedded.Score]
	embedded.Array[[parityArrayLength + embedded.ArrayLength + len("x")]byte]
	embedded.GenericPrivate[parityScore]
	embedded.NestedPrivate
	embedded.NamedPrivate
	embedded.Structure[struct {
		Label    string
		When     time.Time
		Count    parityScore
		private  bool
		Run      func(parityScore) time.Time
		Incoming chan<- parityScore
		Handler  interface {
			Handle(parityScore) time.Time
			private()
		}
		Nested struct {
			hidden int
			Stamp  time.Time
		} `json:"nested"`
	}]
	CreatedAt *time.Time
	Count     embedded.GenericCountAlias[string]
	Private   embedded.GenericPrivate[[]time.Time] `db:",embed"`
}

func TestImportedGenericNamedAndCompositeArguments(t *testing.T) {
	app := newApp(t)
	app.file("embedded/embedded.go", readFixture(t, "embedded/embedded.go"))
	app.file("models.go", readFixture(t, "fixtures/generic_import_model.go"))
	app.mapping("Post", reflect.TypeFor[importedGenericModel]())
	app.generate()
	app.check()
	app.mustCompile(readFixture(t, "fixtures/generic_import_use.go"))
}
