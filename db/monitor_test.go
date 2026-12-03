package db_test

import (
	"context"
	"errors"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

func TestConnectionsSQLiteUnsupported(t *testing.T) {
	conn, err := db.Open(db.Config{URL: "sqlite::memory:"}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	count, supported, err := conn.Connections(t.Context())
	if err != nil || supported || count != 0 {
		t.Fatalf("Connections() = (%d, %t, %v), want (0, false, nil)", count, supported, err)
	}
}

func TestConnectionsUnavailableAndCanceled(t *testing.T) {
	wantErr := errors.New("database not configured")
	unavailable := db.Unavailable(wantErr)

	count, supported, err := unavailable.Connections(t.Context())
	if !errors.Is(err, wantErr) || supported || count != 0 {
		t.Fatalf("Unavailable.Connections() = (%d, %t, %v), want (0, false, %v)", count, supported, err, wantErr)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := unavailable.Connections(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Connections() returned %v, want context.Canceled", err)
	}
}
