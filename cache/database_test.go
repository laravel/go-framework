package cache_test

import (
	"testing"

	"go.laravel.com/cache"
	"go.laravel.com/db"
)

func TestDatabaseStoreExposesItsConnections(t *testing.T) {
	values, locks := new(db.DB), new(db.DB)
	store := cache.NewDatabaseStore(values, "cache", locks, "cache_locks")

	if store.Connection() != values || store.LockConnection() != locks {
		t.Fatal("the store should expose the connections it was built with")
	}
}
