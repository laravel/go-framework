package db

import "context"

// DatabaseBusy is emitted by db:monitor when a database connection's open
// connection count meets or exceeds the configured threshold.
type DatabaseBusy struct {
	// Connection is the configured database connection name.
	Connection string
	// Dialect is the SQL dialect of the connection.
	Dialect Dialect
	// Connections is the number of open connections reported by the server.
	Connections int
	// Max is the configured busy threshold.
	Max int
}

// Connections returns the number of open connections reported by the database
// server for d. It returns false with a nil error when d's dialect has no
// server-side connection count (such as [SQLite]).
func (d *DB) Connections(ctx context.Context) (int, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if d.err != nil {
		return 0, false, d.err
	}

	switch d.dialect {
	case Postgres:
		var count int
		if err := d.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity").Scan(&count); err != nil {
			return 0, true, err
		}
		return count, true, nil
	case MySQL, MariaDB:
		var name string
		var count int
		if err := d.QueryRowContext(ctx, "SHOW STATUS LIKE 'Threads_connected'").Scan(&name, &count); err != nil {
			return 0, true, err
		}
		return count, true, nil
	case SQLite:
		return 0, false, nil
	default:
		return 0, false, nil
	}
}
