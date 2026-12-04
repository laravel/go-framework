package laravel

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/db"
)

type dbMonitorCommand struct {
	app       *App
	databases string
	max       *int
}

func (*dbMonitorCommand) Name() string { return "db:monitor" }
func (*dbMonitorCommand) Description() string {
	return "Monitor the number of connections on the specified databases"
}

func (m *dbMonitorCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&m.databases, "databases", "", "The `databases` to monitor, separated by commas")
	flags.Func("max", "The maximum `count` of connections before an alert is issued", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("expected a whole number")
		}
		if n < 0 {
			return fmt.Errorf("expected 0 or greater, not %d", n)
		}
		m.max = &n
		return nil
	})
}

type dbMonitorTarget struct {
	name string
	conn *db.DB
}

func (m *dbMonitorCommand) Run(ctx context.Context, c *console.Console) error {
	targets, err := m.targets()
	if err != nil {
		return err
	}

	rows := make([][]string, 0, len(targets))
	failing := false
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}

		dialect := dialectLabel(target.conn)
		count, supported, err := target.conn.Connections(ctx)
		if err != nil {
			c.Errorf("couldn't monitor `%s`: %v", target.name, err)
			rows = append(rows, []string{target.name, dialect, "-", c.Paint(console.Error, "ERROR")})
			failing = true
			continue
		}
		if !supported {
			c.Warnf("Database `%s` (%s) does not support connection count monitoring.", target.name, dialect)
			rows = append(rows, []string{target.name, dialect, "-", c.Paint(console.Warning, "UNSUPPORTED")})
			failing = true
			continue
		}

		status := c.Paint(console.Success, "OK")
		if m.max != nil && count >= *m.max {
			status = c.Paint(console.Warning, "ALERT")
			if err := m.app.events.Dispatch(ctx, db.DatabaseBusy{
				Connection:  target.name,
				Dialect:     target.conn.Dialect(),
				Connections: count,
				Max:         *m.max,
			}); err != nil {
				return err
			}
		}

		rows = append(rows, []string{target.name, dialect, strconv.Itoa(count), status})
	}

	table(c, []string{"Connection", "Dialect", "Connections", "Status"}, rows)
	if failing {
		return console.Exit(1)
	}

	return nil
}

func (m *dbMonitorCommand) targets() ([]dbMonitorTarget, error) {
	defaultName := cmp.Or(m.app.Config().Database.Default, "default")
	if m.databases == "" {
		return []dbMonitorTarget{{name: defaultName, conn: m.app.db}}, nil
	}

	var targets []dbMonitorTarget
	for name := range strings.SplitSeq(m.databases, ",") {
		if name == "" {
			return nil, console.Usagef("database connection name cannot be empty")
		}
		var conn *db.DB
		switch {
		case name == defaultName && m.app.db != nil:
			conn = m.app.db
		default:
			var ok bool
			conn, ok = m.app.connections[name]
			if !ok {
				names := slices.Sorted(maps.Keys(m.app.connections))
				if len(names) == 0 {
					return nil, fmt.Errorf("database connection `%s` isn't defined; add it to config.Database.Connections", name)
				}
				return nil, fmt.Errorf("database connection `%s` isn't defined; the connections are `%s`", name, strings.Join(names, "`, `"))
			}
		}
		targets = append(targets, dbMonitorTarget{name: name, conn: conn})
	}

	return targets, nil
}

func dialectLabel(conn *db.DB) string {
	if conn == nil || conn.Dialect() == 0 {
		return "-"
	}
	return conn.Dialect().String()
}
