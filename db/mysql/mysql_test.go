package mysql_test

import (
	"strings"
	"testing"

	driverpkg "github.com/go-sql-driver/mysql"

	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
)

func TestDriverCodeReportsMySQLErrorNumber(t *testing.T) {
	if got := mysql.Driver.Code(&driverpkg.MySQLError{Number: 1064}); got != "1064" {
		t.Errorf("Code = %q, want 1064", got)
	}
}

func TestAnIPv6HostWithoutAPortDialsTheDefaultPort(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "mysql://root@[::1]/app?timeout=1s"}, mysql.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// A server needn't listen there: a failed dial names the address.
	if _, err := conn.Exec(t.Context(), "select 1"); err != nil && strings.Contains(err.Error(), "::1:3306]") {
		t.Errorf("Exec failed with %v, want it to dial [::1]:3306", err)
	}
}
