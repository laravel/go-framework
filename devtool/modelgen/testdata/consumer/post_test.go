package consumer_test

import (
	"reflect"
	"testing"

	"go.laravel.com/devtool/modelgen/testdata/consumer"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
)

func TestCommittedGeneratedFieldsQuerySQLite(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := conn.Context(t.Context())
	if _, err := conn.Exec(ctx, "create table posts (id integer primary key, post_title text, active boolean, published_at datetime, stats_points integer)"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "insert into posts values (1, 'alpha', 1, '2026-01-01 00:00:00', 10), (2, 'beta', 0, null, 20), (3, 'alpine', 1, null, 30)"); err != nil {
		t.Fatal(err)
	}

	f := consumer.PostFields
	for _, tc := range []struct {
		name      string
		predicate model.Predicate[consumer.Post]
		want      []int64
	}{
		{"tagged string", f.Title.Like("al%", true), []int64{3, 1}},
		{"flattened numeric", f.DetailsScore.Ge(20), []int64{3, 2}},
		{"boolean", f.Active.IsFalse(), []int64{2}},
		{"null", f.PublishedAt.IsNull(), []int64{3, 2}},
		{"not null", f.PublishedAt.IsNotNull(), []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := model.Query[consumer.Post]().WhereExpr(tc.predicate).LatestBy(f.ID).Pluck[int64](ctx, "id")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got IDs %v, want %v", got, tc.want)
			}
		})
	}
}
