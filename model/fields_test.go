package model_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

var (
	Articles = model.Fields[Article]()
	Users    = model.Fields[User]()
	Posts    = model.Fields[Post]()
	Orders   = model.Fields[Order]()
	Tickets  = model.Fields[KeyedTicket]()
	Listings = model.Fields[Listing]()
	Flags    = model.Fields[Flagged]()
)

type Stamps struct {
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Place struct {
	City string
}

type Listing struct {
	ID       int64
	Headline string `db:"title"`
	Cache    string `db:"-"`
	Place    Place
	Stamps
}

type Marker struct{}

type Flagged struct {
	ID   int64
	Seen Marker
	Kept Marker
}

func TestColumnNamesTheColumnOfAProbesField(t *testing.T) {
	for name, test := range map[string]struct {
		column func() string
		want   string
	}{
		"a field":                         {func() string { return model.Column(&Articles.Votes) }, "votes"},
		"the ID":                          {func() string { return model.Column(&Articles.ID) }, "id"},
		"a nullable field":                {func() string { return model.Column(&Posts.PublishedAt) }, "published_at"},
		"a nullable key":                  {func() string { return model.Column(&Articles.EditorID) }, "editor_id"},
		"a field with a db tag":           {func() string { return model.Column(&Listings.Headline) }, "title"},
		"a struct column":                 {func() string { return model.Column(&Listings.Place) }, "place"},
		"a field of an embedded struct":   {func() string { return model.Column(&Listings.CreatedAt) }, "created_at"},
		"a field of an embedded pointer":  {func() string { return model.Column(&Tickets.ID) }, "id"},
		"a field beside one":              {func() string { return model.Column(&Tickets.Priority) }, "priority"},
		"an embedded value":               {func() string { return model.Column(&Orders.Total) }, "total"},
		"a column of an embedded value":   {func() string { return model.Column(&Orders.Total.Amount) }, "total_amount"},
		"a renamed embedded value":        {func() string { return model.Column(&Orders.Refunded) }, "refund"},
		"a column of a renamed embedding": {func() string { return model.Column(&Orders.Refunded.Currency) }, "refund_currency"},
		"a probe from an inline Fields":   {func() string { return model.Column(&model.Fields[Article]().Title) }, "title"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := test.column(); got != test.want {
				t.Errorf("the column is %q, want %q", got, test.want)
			}
		})
	}
}

func TestFieldsReturnsTheSameProbe(t *testing.T) {
	if model.Fields[Article]() != Articles {
		t.Error("Fields returned a new probe, want the one it returned before")
	}
	if Tickets.Key == nil {
		t.Error("the probe's embedded pointer is nil, want it allocated so its fields have addresses")
	}
}

func TestColumnBuildsTheSameQueryAsAColumnName(t *testing.T) {
	ctx := db.Unavailable(nil).Context(t.Context())
	for name, queries := range map[string][2]*model.Builder[Article]{
		"WhereGe": {
			model.Query[Article]().WhereGe("votes", 10),
			model.Query[Article]().WhereGe(model.Column(&Articles.Votes), 10),
		},
		"WhereNull": {
			model.Query[Article]().WhereNull("editor_id"),
			model.Query[Article]().WhereNull(model.Column(&Articles.EditorID)),
		},
		"OrderByDesc": {
			model.Query[Article]().OrderByDesc("title"),
			model.Query[Article]().OrderByDesc(model.Column(&Articles.Title)),
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantSQL, wantArgs, err := queries[0].ToSQL(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sql, args, err := queries[1].ToSQL(ctx)
			if err != nil || sql != wantSQL || fmt.Sprint(args) != fmt.Sprint(wantArgs) {
				t.Errorf("the query is %s %v (%v), want %s %v", sql, args, err, wantSQL, wantArgs)
			}
		})
	}

	price := Money{Amount: 1500, Currency: "USD"}
	wantSQL, _, _ := model.Query[Order]().Where("total", "=", price).ToSQL(ctx)
	sql, _, err := model.Query[Order]().WhereEq(model.Column(&Orders.Total), price).ToSQL(ctx)
	if err != nil || sql != wantSQL {
		t.Errorf("the query on an embedded value is %s (%v), want %s", sql, err, wantSQL)
	}
}

func TestColumnNamesARuleColumn(t *testing.T) {
	model.Unique[User](model.Column(&Users.Email))
	model.Exists[User](model.Column(&Users.Email))
}

func TestColumnPanicsWithoutAColumn(t *testing.T) {
	var article Article
	var nothing *int64
	articleColumns := "id, user_id, editor_id, author_email, title, votes"
	listingColumns := "id, title, place, created_at, updated_at"
	for name, test := range map[string]struct {
		use  func()
		want string
	}{
		"nil": {
			func() { model.Column(nothing) },
			"model: Column needs a pointer to a field of a model.Fields probe, not nil",
		},
		"a field of a variable": {
			func() { model.Column(&article.Votes) },
			"model: Column needs a pointer to a field of a model.Fields probe, as in &Posts.Votes for var Posts = model.Fields[Post](), but this *int64 points elsewhere",
		},
		"a field of a new model": {
			func() { model.Column(&(&Article{}).Title) },
			"model: Column needs a pointer to a field of a model.Fields probe, as in &Posts.Votes for var Posts = model.Fields[Post](), but this *string points elsewhere",
		},
		"a relationship": {
			func() { model.Column(&Articles.User) },
			"model: Article's User field is a relationship, not a column: its columns are " + articleColumns,
		},
		"a count": {
			func() { model.Column(&Articles.CommentsCount) },
			`model: Article's CommentsCount field is tagged model:"count", so it isn't a column: its columns are ` + articleColumns,
		},
		"a field tagged db:\"-\"": {
			func() { model.Column(&Listings.Cache) },
			"model: Listing's Cache field isn't one of its columns: its columns are " + listingColumns,
		},
		"a field inside a column": {
			func() { model.Column(&Listings.Place.City) },
			"model: Column was given a *string inside Listing's Place field, the column place: pass a pointer to Place itself",
		},
		"zero-sized fields at one address": {
			func() { model.Column(&Flags.Kept) },
			"model: Flagged's Seen and Kept fields take no space and share an address, so a pointer to one can't tell them apart",
		},
		"a column the queried model doesn't have": {
			func() { model.Query[Article]().WhereEq(model.Column(&Users.Name), "Taylor") },
			`model: Article has no column "name": its columns are ` + articleColumns,
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got := fmt.Sprint(recover()); got != test.want {
					t.Errorf("panicked with %q, want %q", got, test.want)
				}
			}()
			test.use()
		})
	}
}

type noKey struct{ Name string }

func TestFieldsPanicsWithoutAModel(t *testing.T) {
	for name, test := range map[string]struct {
		use  func()
		want string
	}{
		"a pointer": {
			func() { model.Fields[*Article]() },
			"model: a model is a struct value with an ID field, not a pointer: use model_test.Article instead of *model_test.Article",
		},
		"a struct without an ID": {
			func() { model.Fields[noKey]() },
			"model: a model's key is its ID field, but model_test.noKey has no ID column",
		},
		"a join row": {
			func() { model.Fields[partialPostTag]() },
			"model: model_test.partialPostTag holds a PartialTag with its join row, so it has no columns of its own: use model.Fields[PartialTag]()",
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got := fmt.Sprint(recover()); got != test.want {
					t.Errorf("panicked with %q, want %q", got, test.want)
				}
			}()
			test.use()
		})
	}
}

type (
	racerA struct{ ID, Votes int64 }
	racerB struct{ ID, Votes int64 }
	racerC struct{ ID, Votes int64 }
	racerD struct {
		*Key
		Votes int64
	}
)

func TestFieldsAndColumnRunConcurrently(t *testing.T) {
	columns := []func() string{
		func() string { return model.Column(&model.Fields[racerA]().Votes) },
		func() string { return model.Column(&model.Fields[racerB]().Votes) },
		func() string { return model.Column(&model.Fields[racerC]().Votes) },
		func() string { return model.Column(&model.Fields[racerD]().Votes) },
		func() string { return model.Column(&Articles.Votes) },
	}
	var wg sync.WaitGroup
	for range 32 {
		for _, column := range columns {
			wg.Go(func() {
				if got := column(); got != "votes" {
					t.Errorf("the column is %q, want votes", got)
				}
			})
		}
	}
	wg.Wait()
}
