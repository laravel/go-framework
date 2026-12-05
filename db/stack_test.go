package db_test

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

func TestQueryErrorRecordsWhereTheQueryRan(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	err = queryAMissingTable(t, conn)
	queryErr, ok := errors.AsType[*db.QueryError](err)
	if !ok {
		t.Fatalf("err = %T, want *db.QueryError", err)
	}
	functions := functionsOf(queryErr.StackTrace())
	if !strings.HasPrefix(functions, "go.laravel.com/db_test.queryAMissingTable ") {
		t.Errorf("stack = %s, want it to start at the function that ran the query", functions)
	}
}

func queryAMissingTable(t *testing.T, conn *db.DB) error {
	_, err := conn.Exec(t.Context(), "insert into missing (body) values ('x')")

	return err
}

func functionsOf(pcs []uintptr) string {
	var names []string
	frames := runtime.CallersFrames(pcs)
	for {
		frame, more := frames.Next()
		names = append(names, frame.Function)
		if !more {
			return strings.Join(names, " ")
		}
	}
}
