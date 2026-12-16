package postgres_test

import (
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
)

func TestLostConnectionClassification(t *testing.T) {
	for _, code := range []string{"25P03", "57P05", "08007"} {
		if got := postgres.Driver.Failure(&pgconn.PgError{Code: code}); got != db.LostConnection {
			t.Errorf("Failure(%s) = %v, want LostConnection", code, got)
		}
	}
	if got := postgres.Driver.Failure(errors.New("no primary available for branch")); got != db.OtherFailure {
		t.Errorf("non-server error: got %v, want OtherFailure", got)
	}
}

func TestCommitRejectedClassification(t *testing.T) {
	classifier, ok := postgres.Driver.(interface{ CommitRejected(error) bool })
	if !ok {
		t.Fatal("postgres.Driver does not implement CommitRejected")
	}

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"aborted tx commit rollback", pgx.ErrTxCommitRollback, true},
		{"deferred fk violation", &pgconn.PgError{Code: "23503"}, true},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"statement completion unknown", &pgconn.PgError{Code: "40003"}, false},
		{"admin shutdown", &pgconn.PgError{Code: "57P01"}, false},
		{"connection lost", &pgconn.PgError{Code: "08006"}, false},
		{"network eof", io.EOF, false},
		{"plain error", errors.New("timeout"), false},
	} {
		if got := classifier.CommitRejected(tc.err); got != tc.want {
			t.Errorf("%s: CommitRejected = %t, want %t", tc.name, got, tc.want)
		}
	}
}
