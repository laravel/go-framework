package laravel_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
)

type stubSQLDriver struct {
	connections int
	err         error
}

func (s *stubSQLDriver) Open(string) (driver.Conn, error) {
	return &stubConn{connections: s.connections, err: s.err}, nil
}

type stubConn struct {
	connections int
	err         error
}

func (c *stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *stubConn) Close() error                        { return nil }
func (c *stubConn) Begin() (driver.Tx, error)           { return nil, errors.New("not implemented") }

func (c *stubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.err != nil {
		return nil, c.err
	}
	if strings.Contains(query, "pg_stat_activity") {
		return &stubRows{cols: []string{"count"}, vals: []driver.Value{int64(c.connections)}}, nil
	}
	if strings.Contains(query, "Threads_connected") {
		return &stubRows{cols: []string{"Variable_name", "Value"}, vals: []driver.Value{"Threads_connected", int64(c.connections)}}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

type stubRows struct {
	cols []string
	vals []driver.Value
	done bool
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(dest, r.vals)
	return nil
}

type stubDBDriver struct {
	scheme  string
	dialect db.Dialect
	count   int
	err     error
}

func (d stubDBDriver) Schemes() []string        { return []string{d.scheme} }
func (d stubDBDriver) Failure(error) db.Failure { return db.OtherFailure }
func (d stubDBDriver) Code(error) string        { return "" }
func (d stubDBDriver) Open(db.Config) (*sql.DB, db.Dialect, error) {
	return sql.OpenDB(&stubConnector{driver: &stubSQLDriver{connections: d.count, err: d.err}}), d.dialect, nil
}

type stubConnector struct{ driver *stubSQLDriver }

func (c *stubConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open("") }
func (c *stubConnector) Driver() driver.Driver                        { return c.driver }

func TestDBMonitorThresholdsAndEvents(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Env = config.Production
	cfg.Database.URL = "stubpg://localhost/app"
	cfg.Database.Default = "pg"
	cfg.Database.Connections = map[string]config.Connection{
		"pg":    {URL: "stubpg://localhost/app"},
		"mysql": {URL: "stubmysql://localhost/app"},
	}

	client := laraveltest.New(t, laravel.Options{
		Config: cfg,
		Drivers: []db.Driver{
			stubDBDriver{scheme: "stubpg", dialect: db.Postgres, count: 42},
			stubDBDriver{scheme: "stubmysql", dialect: db.MySQL, count: 100},
		},
	})
	events := eventtest.New(client)

	// Without --max, both report OK and no DatabaseBusy events are dispatched.
	res := client.Command("db:monitor --databases=pg,mysql").AssertSuccessful()
	res.AssertOutputContains("pg").
		AssertOutputContains("postgres").
		AssertOutputContains("42").
		AssertOutputContains("mysql").
		AssertOutputContains("mysql").
		AssertOutputContains("100").
		AssertOutputContains("OK")
	events.AssertNotDispatched[db.DatabaseBusy]()

	// With --max=100, pg (42) is OK and mysql (100 >= 100) is ALERT.
	res = client.Command("db:monitor --databases=pg,mysql --max=100").AssertSuccessful()
	res.AssertOutputContains("OK").AssertOutputContains("ALERT")

	events.AssertDispatchedTimes[db.DatabaseBusy](1)
	events.AssertDispatched(func(e db.DatabaseBusy) bool {
		return e == db.DatabaseBusy{Connection: "mysql", Dialect: db.MySQL, Connections: 100, Max: 100}
	})
}

func TestDBMonitorErrorsAndUnsupported(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Env = config.Production
	cfg.Database.URL = "sqlite::memory:"
	cfg.Database.Default = "sqlite"
	cfg.Database.Connections = map[string]config.Connection{
		"sqlite": {URL: "sqlite::memory:"},
		"broken": {URL: "stuberr://localhost/app"},
	}

	client := laraveltest.New(t, laravel.Options{
		Config: cfg,
		Drivers: []db.Driver{
			sqlite.Driver,
			stubDBDriver{scheme: "stuberr", dialect: db.Postgres, err: errors.New("connection refused")},
		},
	})

	client.Command("db:monitor --max=-1").AssertExitCode(2)
	client.Command("db:monitor --databases=sqlite,").AssertExitCode(2)
	client.Command("db:monitor --databases=missing").AssertFailed().
		AssertErrorOutputContains("database connection `missing` isn't defined")

	client.Command("db:monitor").AssertExitCode(1).
		AssertOutputContains("UNSUPPORTED").
		AssertOutputContains("-").
		AssertErrorOutputContains("does not support connection count monitoring")

	client.Command("db:monitor --databases=broken").AssertExitCode(1).
		AssertOutputContains("ERROR").
		AssertErrorOutputContains("connection refused")
}

func TestDBMonitorCanceledContextAndDiscovery(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Env = config.Production
	cfg.Database.URL = "sqlite::memory:"

	app, err := laravel.New(laravel.Options{
		Config:  cfg,
		Drivers: []db.Driver{sqlite.Driver},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := app.Call(ctx, console.New(nil, nil, nil), "db:monitor"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Call with canceled context returned %v, want context.Canceled", err)
	}

	client := laraveltest.New(t, laravel.Options{Config: cfg, Drivers: []db.Driver{sqlite.Driver}})
	client.Command("list").AssertSuccessful().AssertOutputContains("db:monitor")
	client.Command("help db:monitor").AssertSuccessful().
		AssertOutputContains("--databases").
		AssertOutputContains("--max")
}
