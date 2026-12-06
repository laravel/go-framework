package main

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"go.laravel.com/db"
)

func TestInvalidEmbedPositionAndMessage(t *testing.T) {
	for _, typ := range []string{"int", "*Money", "Pointer"} {
		t.Run(typ, func(t *testing.T) {
			app := newApp(t)
			app.file("model.go", "package example\ntype Money struct { Value int }\ntype Pointer = *Money\n//laravel:model\ntype Post struct {\n Value "+typ+" `db:\",embed\"`\n}\n")
			err := app.tryGenerate()
			want := fmt.Sprintf("%s:6:2: db embed requires a struct value", filepath.Join(app.dir, "model.go"))
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
		})
	}
}

type parityBase struct {
	ID      int64
	Title   string
	Ignored string `db:"-"`
}

type parityMoney struct {
	Amount   int64
	Currency string `db:"code"`
}

type parityModel struct {
	parityBase
	Title    string      `db:"title"`
	Total    parityMoney `db:"price,embed"`
	Relation *parityBase `model:"belongs_to"`
}

type ParityNested struct {
	Value int64
}

type ParityEmbedded struct {
	ParityNested
	Value string
	Other bool
}

type parityNestedModel struct {
	*ParityEmbedded
	Details ParityEmbedded `db:",embed"`
}

type parityFirst struct {
	First int `db:"shared"`
}

type paritySecond struct {
	Second string `db:"shared"`
}

type parityCollisionModel struct {
	parityFirst
	paritySecond
}

type ParityTime = time.Time
type ParityClock time.Time
type parityTimeModel struct {
	ParityTime
	ParityClock
}

type ParityPointer = *ParityNested
type parityPointerModel struct {
	ParityPointer
}

type parityMatrixDeep struct {
	Deep int64 `db:"depth"`
}

type parityMatrixFirst struct {
	parityMatrixDeep
	First int64 `db:"equal"`
}

type ParityMatrixSecond struct {
	Second string `db:"equal"`
	Near   string `db:"depth"`
}

type parityMatrixInner struct {
	Amount int64 `db:"value"`
}

type parityMatrixOuter struct {
	Inner parityMatrixInner `db:"part,embed"`
}

type parityMatrixModel struct {
	parityMatrixFirst
	*ParityMatrixSecond
	Nested  parityMatrixOuter `db:"total,embed"`
	Pointer *int64
	Alias   ParityPointer `db:"alias"`
	hidden  string
	Ignored string             `db:"-"`
	Related *parityMatrixInner `model:"belongs_to"`
}

const matrixUse = `package example
func useFields(p ParityNested) {
	parityMatrixModelFields.Near.Eq("near")
	parityMatrixModelFields.First.Ge(int64(1))
	parityMatrixModelFields.NestedInnerAmount.Ge(int64(2))
	parityMatrixModelFields.Pointer.Eq(int64(3))
	parityMatrixModelFields.Alias.Eq(p)
}
`

func TestMappingParityMatrixWinnersAndTypes(t *testing.T) {
	if (parityMatrixModel{hidden: "not a column"}).hidden != "not a column" {
		t.Fatal("unexported field missing from parity model")
	}
	app := newApp(t)
	app.file("model.go", readFixture(t, "fixtures/mapping_matrix.go"))
	mapped := app.mapping("parityMatrixModel", reflect.TypeFor[parityMatrixModel]())
	runtimeFields := db.Fields(reflect.TypeFor[parityMatrixModel]())
	expected := []struct{ name, column, leaf, kind string }{
		{"Near", "depth", "Near", "string"},
		{"First", "equal", "First", "int64"},
		{"NestedInnerAmount", "total_part_value", "Amount", "int64"},
		{"Pointer", "pointer", "Pointer", "*int64"},
		{"Alias", "alias", "Alias", "*main.ParityNested"},
	}
	if len(mapped) != len(expected) || len(runtimeFields) != len(expected) {
		t.Fatalf("mapped %v and db.Fields %v; expected %d fields", mapped, runtimeFields, len(expected))
	}
	for i, want := range expected {
		t.Run(want.column, func(t *testing.T) {
			field := runtimeFields[i]
			typ := reflect.TypeFor[parityMatrixModel]()
			var leaf reflect.StructField
			for _, index := range field.Index {
				if typ.Kind() == reflect.Pointer {
					typ = typ.Elem()
				}
				leaf = typ.Field(index)
				typ = leaf.Type
			}
			if mapped[i].name != want.name || mapped[i].column != want.column ||
				field.Column != want.column || leaf.Name != want.leaf || leaf.Type.String() != want.kind {
				t.Fatalf("mapped %s/%s; db column %s, leaf %s (%s); want %+v",
					mapped[i].name, mapped[i].column, field.Column, leaf.Name, leaf.Type, want)
			}
		})
	}
	app.generate()
	app.mustCompile(matrixUse)
}

const embedUse = `package example
func useFields() {
	parityModelFields.ID.Eq(int64(1))
	parityModelFields.Title.Eq("title")
	parityModelFields.TotalAmount.Eq(int64(42))
	parityModelFields.TotalCurrency.Eq("USD")
}
`

func TestEmbeddedFieldMappingsMatchDBFields(t *testing.T) {
	app := newApp(t)
	app.file("model.go", readFixture(t, "fixtures/mapping_embed.go"))
	app.mapping("parityModel", reflect.TypeFor[parityModel]())
	app.generate()
	app.output("parity_model.gen.go", `NewNumericField[parityModel, int64]("price_amount")`, `NewStringField[parityModel, string]("price_code")`)
	app.mustCompile(embedUse)
}

const nestedUse = `package example
func useFields() {
	parityNestedModelFields.Value.Eq("outer")
	parityNestedModelFields.Other.IsTrue()
	parityNestedModelFields.DetailsValue.Eq("inner")
	parityNestedModelFields.DetailsOther.IsTrue()
}
`

func TestNestedEmbeddedMappingsMatchDBFields(t *testing.T) {
	app := newApp(t)
	app.file("model.go", readFixture(t, "fixtures/mapping_nested.go"))
	app.mapping("parityNestedModel", reflect.TypeFor[parityNestedModel]())
	app.generate()
	app.mustCompile(nestedUse)
}

func TestFlattenedFieldNameCollision(t *testing.T) {
	app := newApp(t)
	app.file("model.go", "package example\ntype Money struct { Amount int }\n//laravel:model\ntype Post struct { Total Money `db:\",embed\"`; TotalAmount int `db:\"other\"` }\n")
	app.requireError(app.tryGenerate(), "collides", "model.go", "TotalAmount")
}

func TestEqualDepthColumnCollisionMatchesDBFields(t *testing.T) {
	app := newApp(t)
	app.file("model.go", readFixture(t, "fixtures/mapping_collision.go"))
	got := app.mapping("parityCollisionModel", reflect.TypeFor[parityCollisionModel]())
	if len(got) != 1 || got[0].name != "First" {
		t.Fatalf("generated mappings %v", got)
	}
}

func TestEmbeddedTimeAliasAndDefinedTypeMatchDBFields(t *testing.T) {
	app := newApp(t)
	app.file("model.go", `package example
import "time"
type ParityTime = time.Time
type ParityClock time.Time
//laravel:model
type parityTimeModel struct { ParityTime; ParityClock }
`)
	app.mapping("parityTimeModel", reflect.TypeFor[parityTimeModel]())
}

func TestEmbeddedPointerAliasMatchesDBFields(t *testing.T) {
	app := newApp(t)
	app.file("model.go", `package example
type ParityNested struct { Value int64 }
type ParityPointer = *ParityNested
//laravel:model
type parityPointerModel struct { ParityPointer }
`)
	app.mapping("parityPointerModel", reflect.TypeFor[parityPointerModel]())
}
