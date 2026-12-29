package db_test

import (
	"encoding/json/v2"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
)

type Preferences struct {
	Theme  string `json:"theme"`
	Digest bool   `json:"digest"`
}

func TestJSONColumnsBindScanAndEncodeTheirValue(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB) {
		create(t, conn, "jsontest_accounts", func(table *db.Blueprint) {
			table.ID()
			table.String("name")
			table.JSON("steps")
			table.JSONB("preferences").Nullable()
		})
		ctx := conn.Context(t.Context())

		err := db.Table("jsontest_accounts").On(conn).Insert(ctx,
			db.Values{"name": "taylor", "steps": db.JSON[[]string]{V: []string{"Log in", "Open \"Billing\""}}, "preferences": &db.JSON[Preferences]{V: Preferences{Theme: "dark", Digest: true}}},
			db.Values{"name": "abigail", "steps": db.JSON[[]string]{}, "preferences": (*db.JSON[Preferences])(nil)},
		)
		if err != nil {
			t.Fatal(err)
		}

		dark, err := db.Table("jsontest_accounts").On(conn).Where("preferences->theme", "=", "dark").Pluck[string](ctx, "name")
		if err != nil {
			t.Fatal(err)
		}
		if len(dark) != 1 || dark[0] != "taylor" {
			t.Errorf("the accounts whose preferences->theme is dark are %q, want [taylor]", dark)
		}

		type Account struct {
			ID          int64                 `json:"-"`
			Name        string                `json:"name"`
			Steps       db.JSON[[]string]     `json:"steps"`
			Preferences *db.JSON[Preferences] `json:"preferences"`
		}
		accounts, err := db.Table("jsontest_accounts").On(conn).OrderBy("id").Get[Account](ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(accounts) != 2 {
			t.Fatalf("got %d accounts, want 2", len(accounts))
		}
		taylor, abigail := accounts[0], accounts[1]
		if len(taylor.Steps.V) != 2 || taylor.Steps.V[1] != `Open "Billing"` || taylor.Preferences == nil || taylor.Preferences.V != (Preferences{Theme: "dark", Digest: true}) {
			t.Errorf("taylor scans as %+v and %+v", taylor.Steps.V, taylor.Preferences)
		}
		if abigail.Steps.V == nil || len(abigail.Steps.V) != 0 || abigail.Preferences != nil {
			t.Errorf("abigail scans as %#v and %+v, want an empty list and nil", abigail.Steps.V, abigail.Preferences)
		}

		encoded, err := json.Marshal(accounts)
		if err != nil {
			t.Fatal(err)
		}
		want := `[{"name":"taylor","steps":["Log in","Open \"Billing\""],"preferences":{"theme":"dark","digest":true}},{"name":"abigail","steps":[],"preferences":null}]`
		if string(encoded) != want {
			t.Errorf("the accounts encode as\n%s\nwant\n%s", encoded, want)
		}

		var decoded []Account
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded) != 2 || decoded[0].Preferences.V.Theme != "dark" || decoded[0].Steps.V[0] != "Log in" {
			t.Errorf("the accounts decode as %+v", decoded)
		}
	})
}

func TestJSONColumnsCompareWithJSONValues(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB) {
		create(t, conn, "jsontest_tickets", func(table *db.Blueprint) {
			table.ID()
			table.String("name")
			table.JSONB("steps")
			table.JSONB("details")
		})
		ctx := conn.Context(t.Context())
		tickets := db.Table("jsontest_tickets").On(conn)
		login, billing := db.NewJSON([]string{"Log in"}), db.NewJSON([]string{"Open", "Billing"})
		err := tickets.Insert(ctx,
			db.Values{"name": "login", "steps": login, "details": db.NewJSON(map[string]any{"steps": login})},
			db.Values{"name": "billing", "steps": billing, "details": db.NewJSON(map[string]any{"steps": billing})},
		)
		if err != nil {
			t.Fatal(err)
		}

		reversed := db.NewJSON([]string{"Billing", "Open"})
		cases := []struct {
			name  string
			query *db.Query
			want  []string
		}{
			{"equal", tickets.Where("steps", "=", billing), []string{"billing"}},
			{"equal to a pointer", tickets.Where("steps", "=", &billing), []string{"billing"}},
			{"not equal", tickets.Where("steps", "!=", billing), []string{"login"}},
			{"in", tickets.WhereIn("steps", []any{billing, db.NewJSON([]string{})}), []string{"billing"}},
			{"not in", tickets.WhereNotIn("steps", []any{billing, db.NewJSON([]string{})}), []string{"login"}},
			{"distinct", tickets.WhereDistinctFrom("steps", billing), []string{"login"}},
			{"a subquery", tickets.WhereSub(db.Table("jsontest_tickets").Select("steps").Where("name", "=", "login"), "=", login), []string{"login", "billing"}},
			{"path equal", tickets.Where("details->steps", "=", billing), []string{"billing"}},
			{"path reversed", tickets.Where("details->steps", "=", reversed), []string{}},
			{"path not equal", tickets.Where("details->steps", "!=", billing), []string{"login"}},
			{"path in", tickets.WhereIn("details->steps", []any{reversed, billing}), []string{"billing"}},
			{"path not in", tickets.WhereNotIn("details->steps", []any{reversed, billing}), []string{"login"}},
		}
		for _, c := range cases {
			names, err := c.query.OrderBy("id").Pluck[string](ctx, "name")
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if diff := cmp.Diff(c.want, names); diff != "" {
				t.Errorf("%s: names differ (-want +got):\n%s", c.name, diff)
			}
		}
	})
}

func TestJSONColumnsCompareAfterAPathUpdate(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB) {
		if conn.Dialect() == db.SQLite {
			t.Skip("SQLite compares a JSON column as text")
		}
		create(t, conn, "jsontest_settings", func(table *db.Blueprint) {
			table.ID()
			table.JSONB("options").Nullable()
		})
		ctx := conn.Context(t.Context())
		settings := db.Table("jsontest_settings").On(conn)
		if err := settings.Insert(ctx, db.Values{"options": db.NewJSON(map[string]any{"theme": "dark", "size": 3})}); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.Update(ctx, db.Values{"options->theme": "light"}); err != nil {
			t.Fatal(err)
		}

		type options struct {
			Theme string `json:"theme"`
			Size  int    `json:"size"`
		}
		light, other := db.NewJSON(options{"light", 3}), db.NewJSON(options{"Light", 3})
		var missing *db.JSON[options]
		cases := []struct {
			name  string
			query *db.Query
			want  int
		}{
			{"equal", settings.Where("options", "=", light), 1},
			{"equal in another case", settings.Where("options", "=", other), 0},
			{"equal to a nil pointer", settings.Where("options", "=", missing), 0},
			{"not equal", settings.Where("options", "!=", light), 0},
			{"distinct", settings.WhereDistinctFrom("options", light), 0},
			{"in", settings.WhereIn("options", []any{other, light, nil}), 1},
			{"not in", settings.WhereNotIn("options", []any{other, light}), 0},
			{"a subquery", settings.WhereSub(db.Table("jsontest_settings").Select("options").Limit(1), "=", light), 1},
		}
		for _, c := range cases {
			count, err := c.query.Count(ctx)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if count != c.want {
				t.Errorf("%s: matched %d rows, want %d", c.name, count, c.want)
			}
		}
	})
}

func TestJSONColumnsRejectInvalidJSON(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB) {
		create(t, conn, "jsontest_notes", func(table *db.Blueprint) {
			table.ID()
			table.Text("steps")
		})
		ctx := conn.Context(t.Context())
		if _, err := conn.Exec(ctx, "insert into jsontest_notes (steps) values (?)", "not json"); err != nil {
			t.Fatal(err)
		}

		type noteRow struct{ Steps db.JSON[[]string] }
		_, err := conn.SelectOne[noteRow](ctx, "select steps from jsontest_notes")
		if err == nil {
			t.Fatal("scanning text that isn't JSON succeeded")
		}
	})
}
