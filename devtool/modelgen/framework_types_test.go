package main

import (
	"reflect"
	"testing"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/numeric"
)

type acceptanceTimeAlias = time.Time
type acceptanceTimeAliasChain = acceptanceTimeAlias
type acceptanceDistinctTime time.Time

type frameworkTypeModel struct {
	ID          int64
	StartedAt   acceptanceTimeAliasChain
	Other       time.Time
	Distinct    acceptanceDistinctTime
	PublishedAt *acceptanceTimeAliasChain
	DueOn       *date.Date
	Amount      *numeric.Decimal
	Options     *db.JSON[map[string]any]
}

const frameworkTypesModel = `package frameworktypes
import (
	"time"
	"example.test/times"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/numeric"
)
type TimeAlias = time.Time
type TimeAliasChain = TimeAlias
type DistinctTime time.Time
//laravel:model
type Invoice struct {
	ID int64
	StartedAt TimeAliasChain
	Other times.Alias
	Distinct DistinctTime
	PublishedAt *TimeAliasChain
	DueOn *date.Date
	Amount *numeric.Decimal
	Options *db.JSON[map[string]any]
}
`

const frameworkTypesUse = `package frameworktypes
import (
	"time"
	"go.laravel.com/date"
	"go.laravel.com/model"
)
func query() {
	f := InvoiceFields
	model.Query[Invoice]().WhereExpr(
		f.StartedAt.After(time.Now()),
		f.Other.Before(time.Now()),
		f.Distinct.Eq(DistinctTime(time.Now())),
		f.PublishedAt.Eq(time.Now()),
		f.DueOn.IsNotNull(),
		f.DueOn.Eq(date.Date{Year: 2026, Month: 1, Day: 1}),
		f.Amount.IsNull(),
		f.Options.IsNotNull(),
	)
}
`

func TestFrameworkNullableTypesAndTimeAliases(t *testing.T) {
	app := newApp(t)
	app.file("times/times.go", "package times\nimport \"time\"\ntype Alias = time.Time\n")
	app.file("models.go", frameworkTypesModel)
	app.generate()
	app.columns("invoice.gen.go", reflect.TypeFor[frameworkTypeModel]())
	app.mustCompile(frameworkTypesUse)
	app.check()
}
