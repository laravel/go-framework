package laravel_test

import (
	"fmt"
	"path/filepath"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
)

func TestDBMonitorCountsTheServersOpenConnections(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: databaseDrivers})
		dispatched := eventtest.New(client)

		unlimited := client.Command("db:monitor").AssertSuccessful().AssertOutputMissing("busy")
		client.Command("db:monitor --max=1000000").AssertSuccessful().AssertOutputMissing("busy")
		dispatched.AssertNothingDispatched()

		result := client.Command("db:monitor --max=1").AssertSuccessful()
		if conn.Dialect() == db.SQLite {
			// SQLite has no server, so it has no count.
			result.AssertOutputContains("Connection  Open connections  Status\ndefault\n")
			dispatched.AssertNothingDispatched()
			return
		}
		unlimited.AssertOutputContains("  ok\n")
		// The command's own connection is open while it counts.
		busy := dispatched.Dispatched[db.Busy]()
		if len(busy) != 1 || busy[0].Connection != "default" || busy[0].OpenConnections < 1 {
			t.Fatalf("db:monitor --max=1 dispatched %v, want one db.Busy for default", busy)
		}
		result.AssertOutputContains(fmt.Sprintf("\ndefault     %-16d  busy\n", busy[0].OpenConnections))
	})
}

func TestDBMonitorChecksTheNamedConnections(t *testing.T) {
	dir := t.TempDir()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "database.sqlite")
	cfg.Database.Connections = map[string]config.Connection{"reporting": {URL: "sqlite:" + filepath.Join(dir, "reporting.sqlite")}}
	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: databaseDrivers})

	client.Command("db:monitor --databases=default,reporting").AssertSuccessful().
		AssertOutputContains("Connection  Open connections  Status\ndefault\nreporting\n")
	client.Command("db:monitor --databases=reports").AssertFailed().
		AssertErrorOutputContains("database connection `reports` isn't defined; the connections are `reporting`")

	// A connection named default is the one checked, not the default
	// database, and the error names it. Nothing listens on port 1.
	named := laraveltest.Config()
	named.Database.URL = cfg.Database.URL
	named.Database.Connections = map[string]config.Connection{"default": {URL: "postgres://laravel@127.0.0.1:1/laravel"}}
	laraveltest.New(t, laravel.Options{Config: named, Drivers: databaseDrivers}).Command("db:monitor --databases=default").
		AssertFailed().
		AssertErrorOutputContains("database connection `default` couldn't be monitored: ").
		AssertErrorOutputContains("127.0.0.1:1")
}
