package main

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

type acceptanceBase struct {
	ID int64
}

type acceptanceMoney struct {
	Amount int64
}

type acceptancePost struct {
	acceptanceBase
	Title       string `db:"post_title"`
	Votes       int64
	PublishedAt *time.Time
	CreatedAt   time.Time
	Active      bool
	Total       acceptanceMoney `db:",embed"`
	Ignored     string          `db:"-"`
	User        *acceptanceUser `model:"belongs_to"`
}

type acceptanceUser struct {
	ID    int64
	Email string
}

const acceptanceUsage = `package acceptance
import ("time"; "go.laravel.com/model")
func check() {
	p := PostFields
	_, _, _ = time.Now, model.Query[Post], p
	%s
}
`

func TestGeneratedFieldsCompileAndMatchDB(t *testing.T) {
	app := newApp(t)
	app.file("models.go", readFixture(t, "fixtures/acceptance_models.go"))
	app.generate()
	app.columns("post.gen.go", reflect.TypeFor[acceptancePost]())
	for _, test := range []struct{ name, code, diagnostic string }{
		{"valid", `model.Query[Post]().WhereExpr(p.Title.Like("A%", false), p.Votes.Ge(10), p.Active.IsTrue(), p.PublishedAt.IsNotNull(), p.CreatedAt.After(time.Now())).LatestBy(p.PublishedAt)`, ""},
		{"wrong value", `p.Votes.Ge("10")`, "cannot use"},
		{"unknown field", `p.PublishAt.IsNotNull()`, "p.PublishAt undefined"},
		{"unsupported operation", `p.CreatedAt.Like("x", false)`, "p.CreatedAt.Like undefined"},
		{"wrong predicate owner", `model.Query[Post]().WhereExpr(UserFields.Email.Eq("x"))`, "cannot use"},
		{"wrong order owner", `model.Query[Post]().LatestBy(UserFields.Email)`, "cannot use"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sub := app.child(t)
			source := fmt.Sprintf(acceptanceUsage, test.code)
			if test.diagnostic == "" {
				sub.mustCompile(source)
				return
			}
			sub.mustNotCompile(source, test.diagnostic)
		})
	}
}
