package laravel

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/db"
)

type dbMonitorCommand struct {
	app *App

	databases string
	max       int
}

func (*dbMonitorCommand) Name() string        { return "db:monitor" }
func (*dbMonitorCommand) Description() string { return "Monitor open database connections" }

func (m *dbMonitorCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&m.databases, "databases", "", "Monitor the connections with these comma-separated `names`, instead of the default database")
	flags.IntVar(&m.max, "max", 0, "Dispatch db.Busy for each database with at least this `count` of open connections")
}

// Run lists how many connections each database's server has open, then
// dispatches [db.Busy] for each one at or over --max.
func (m *dbMonitorCommand) Run(ctx context.Context, c *console.Console) error {
	var rows [][]string
	var busy []db.Busy
	for name := range strings.SplitSeq(m.databases, ",") {
		// Unless a connection has that name, default is the default
		// database, which without DB_CONNECTION isn't a named connection.
		if _, named := m.app.Config().Database.Connections[name]; !named && name == "default" {
			name = ""
		}
		target, err := m.app.migrationTarget(name)
		if err != nil {
			return err
		}
		open, counted, err := serverConnections(ctx, target.conn)
		switch {
		case err != nil:
			return fmt.Errorf("database connection `%s` couldn't be monitored: %w", target.connection, err)
		case !counted:
			rows = append(rows, []string{target.connection, "", ""})
		case m.max > 0 && open >= m.max:
			rows = append(rows, []string{target.connection, strconv.Itoa(open), c.Paint(console.Warning, "busy")})
			busy = append(busy, db.Busy{Connection: target.connection, OpenConnections: open})
		default:
			rows = append(rows, []string{target.connection, strconv.Itoa(open), c.Paint(console.Success, "ok")})
		}
	}
	table(c, []string{"Connection", "Open connections", "Status"}, rows)

	for _, e := range busy {
		if err := m.app.events.Dispatch(ctx, e); err != nil {
			return err
		}
	}

	return nil
}

// serverConnections returns how many connections conn's database server has
// open, using Laravel Classic's queries. It asks the writer, never a read
// replica, so each run counts the same server. SQLite has no server, so it
// has no count.
func serverConnections(ctx context.Context, conn *db.DB) (open int, counted bool, err error) {
	var query string
	switch conn.Dialect() {
	case db.SQLite:
		return 0, false, nil
	case db.Postgres:
		query = "select count(*) from pg_stat_activity"
	case db.MySQL:
		query = "select variable_value from performance_schema.session_status where variable_name = 'threads_connected'"
	case db.MariaDB:
		query = "select variable_value from information_schema.global_status where variable_name = 'THREADS_CONNECTED'"
	}
	open, err = conn.Writer().SelectOne[int](ctx, query)

	return open, err == nil, err
}
