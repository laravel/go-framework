package db_test

import (
	"testing"

	"go.laravel.com/db"
)

func TestTableNameSeparatesAcronyms(t *testing.T) {
	if got := db.TableName("APIKey"); got != "a_p_i_keys" {
		t.Fatalf("got %q, want a_p_i_keys", got)
	}
}
