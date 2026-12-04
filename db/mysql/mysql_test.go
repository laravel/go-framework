package mysql_test

import (
	"strings"
	"testing"

	driverpkg "github.com/go-sql-driver/mysql"

	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
)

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

func TestMariaDBsSnapshotConflictFailsAsADeadlock(t *testing.T) {
	// MariaDB 11.8 turns on innodb_snapshot_isolation by default, so a
	// transaction that writes a row another changed after its snapshot
	// fails with 1020, "Record has changed since last read". Like a
	// deadlock, it can succeed when the transaction runs again.
	for _, number := range []uint16{1213, 1020} {
		if got := mysql.Driver.Failure(&driverpkg.MySQLError{Number: number}); got != db.Deadlock {
			t.Errorf("error %d failed as %v, want Deadlock", number, got)
		}
	}
}
