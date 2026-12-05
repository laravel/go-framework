package db_test

import (
	"encoding/json/v2"
	"testing"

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

func TestJSONColumnsScanAnEmptyPHPArrayIntoAnEmptyMap(t *testing.T) {
	type Settings map[string]string
	for _, src := range []any{"[]", []byte(" [ ] ")} {
		var attributes db.JSON[map[string]any]
		if err := attributes.Scan(src); err != nil {
			t.Fatalf("scanning %q into a map: %v", src, err)
		}
		if attributes.V == nil || len(attributes.V) != 0 {
			t.Errorf("scanning %q gives %#v, want an empty map", src, attributes.V)
		}

		var settings db.JSON[Settings]
		if err := settings.Scan(src); err != nil {
			t.Fatalf("scanning %q into a named map: %v", src, err)
		}
		if settings.V == nil || len(settings.V) != 0 {
			t.Errorf("scanning %q gives %#v, want an empty map", src, settings.V)
		}
	}

	var preferences db.JSON[Preferences]
	if err := preferences.Scan("[]"); err != nil || preferences.V != (Preferences{}) {
		t.Errorf("scanning [] into a struct gives %#v and %v, want empty preferences", preferences.V, err)
	}

	var account db.JSON[struct {
		Settings map[string]string `json:"settings"`
		Digest   Preferences       `json:"digest"`
		Steps    db.JSON[[]string] `json:"steps"`
		Lists    [][]string        `json:"lists"`
	}]
	err := account.Scan(`{"settings": [], "digest": [ ], "steps": [], "lists": [[]]}`)
	if err != nil {
		t.Fatalf("scanning nested [] values: %v", err)
	}
	if account.V.Settings == nil || len(account.V.Settings) != 0 || account.V.Digest != (Preferences{}) {
		t.Errorf("scanning nested [] gives %#v, want an empty map and empty preferences", account.V)
	}
	if account.V.Steps.V == nil || len(account.V.Lists) != 1 || account.V.Lists[0] == nil {
		t.Errorf("scanning nested [] lists gives %#v, want empty slices", account.V)
	}

	var attributes db.JSON[map[string]any]
	if err := attributes.Scan("[1]"); err == nil {
		t.Error("scanning a non-empty list into a map succeeded")
	}
	if err := preferences.Scan(`{"theme": [1]}`); err == nil {
		t.Error("scanning a non-empty list into a string succeeded")
	}

	var steps db.JSON[[]string]
	if err := steps.Scan("[]"); err != nil || steps.V == nil || len(steps.V) != 0 {
		t.Errorf("scanning [] into a slice gives %#v and %v, want an empty slice", steps.V, err)
	}
}
