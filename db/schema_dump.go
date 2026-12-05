package db

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A SchemaDump is a database's schema, followed by the rows of its
// migrations table, that [DB.DumpSchema] writes and [Migrator.Schema] loads.
type SchemaDump struct {
	// Path names the dump in messages, such as
	// database/schema/default-schema.sql. A path ending in .dump is a
	// pg_dump archive, which pg_restore loads. Any other path holds SQL.
	Path string
	// Contents is the dump itself.
	Contents []byte
}

// DumpSchema writes the database's schema to the file at path, followed by
// the rows of its migrations table unless withoutMigrationData is true. It
// runs the database's command-line client, which must be installed: pg_dump
// for PostgreSQL, mysqldump for MySQL, mariadb-dump (or mysqldump) for
// MariaDB, and sqlite3 for SQLite.
// The client gets the password through PGPASSWORD or a temporary MySQL
// option file, never its arguments. It reads the schema from the writer,
// never a read replica.
func (d *DB) DumpSchema(ctx context.Context, path string, withoutMigrationData bool) error {
	d = d.Writer()
	switch {
	case d.err != nil:
		return d.err
	case d.tx != nil:
		return errors.New("db: dumping a schema needs a connection pool, but this DB is a transaction")
	}

	migrationData := false
	if !withoutMigrationData {
		var err error
		if migrationData, err = d.Schema().HasTable(ctx, migrationsTable); err != nil {
			return err
		}
	}

	var dump []byte
	var err error
	switch d.dialect {
	case Postgres:
		dump, err = d.dumpPostgres(ctx, migrationData)
	case MySQL, MariaDB:
		dump, err = d.dumpMySQL(ctx, migrationData)
	default:
		dump, err = d.dumpSQLite(ctx, migrationData)
	}
	if err != nil {
		return err
	}

	return os.WriteFile(path, dump, 0o644)
}

// loadSchema runs a schema dump on the database with its command-line
// client, or on an in-memory SQLite database, on the database itself.
func (d *DB) loadSchema(ctx context.Context, dump SchemaDump) error {
	switch d.dialect {
	case Postgres:
		args, env, err := d.postgresArguments()
		if err != nil {
			return err
		}
		// Without ON_ERROR_STOP, psql exits with 0 after a statement fails.
		client, flags := "psql", []string{"-v", "ON_ERROR_STOP=1", "--file=-"}
		if strings.HasSuffix(dump.Path, ".dump") {
			client, flags = "pg_restore", []string{"--no-owner", "--no-acl", "--clean", "--if-exists"}
		}
		_, err = run(ctx, client, slices.Concat(flags, args), env, dump.Contents)
		d.closeIdleConnections()

		return err
	case MySQL, MariaDB:
		options, database, err := d.mysqlOptions()
		if err != nil {
			return err
		}
		defer os.Remove(options)
		_, err = run(ctx, d.mysqlClient("mysql"), []string{"--defaults-extra-file=" + options, "--database=" + database}, nil, dump.Contents)

		return err
	}

	path, memory := d.sqlitePath()
	if memory {
		// The in-memory database belongs to the pool's connection, which
		// sqlite3 can't reach.
		_, err := d.pool.ExecContext(ctx, string(dump.Contents))

		return d.wrap("load the schema dump", err)
	}
	_, err := run(ctx, "sqlite3", []string{path}, nil, dump.Contents)

	return err
}

// closeIdleConnections closes the pool's idle connections after a client
// changed the tables. A connection's prepared statements describe the
// tables as they were, so the first query of each on a table with other
// column types would fail with "cached plan must not change result type".
// The connection that holds the migration lock isn't idle, so it keeps it.
func (d *DB) closeIdleConnections() {
	d.pool.SetMaxIdleConns(0)
	d.pool.SetMaxIdleConns(d.pool.Stats().MaxOpenConnections)
}

func (d *DB) dumpPostgres(ctx context.Context, migrationData bool) ([]byte, error) {
	args, env, err := d.postgresArguments()
	if err != nil {
		return nil, err
	}
	base := []string{"--no-owner", "--no-acl"}

	dump, err := run(ctx, "pg_dump", slices.Concat(base, args, []string{"--schema-only"}), env, nil)
	if err != nil || !migrationData {
		return dump, err
	}

	// pg_dump's search path is empty, so the table needs its schema.
	schema, err := d.SelectOne[string](ctx, "select current_schema()")
	if err != nil {
		return nil, err
	}
	data, err := run(ctx, "pg_dump", slices.Concat(base, args, []string{"-t", schema + "." + migrationsTable, "--data-only"}), env, nil)

	return append(dump, data...), err
}

// postgresArguments returns the connection arguments of pg_dump, pg_restore,
// and psql, and their environment, which holds the password.
func (d *DB) postgresArguments() (args, env []string, err error) {
	u, err := url.Parse(d.url)
	if err != nil {
		return nil, nil, fmt.Errorf("db: the database URL isn't valid: %w", errors.Unwrap(err))
	}
	query := u.Query()
	user, password := query.Get("user"), query.Get("password")
	if u.User != nil {
		user = u.User.Username()
		if p, ok := u.User.Password(); ok {
			password = p
		}
	}

	for flag, value := range map[string]string{
		"--host":     cmp.Or(u.Hostname(), query.Get("host")),
		"--port":     cmp.Or(u.Port(), query.Get("port")),
		"--username": user,
		"--dbname":   cmp.Or(strings.TrimPrefix(u.Path, "/"), query.Get("dbname")),
	} {
		if value != "" {
			args = append(args, flag+"="+value)
		}
	}
	slices.Sort(args)
	if password != "" {
		env = append(env, "PGPASSWORD="+password)
	}
	if mode := query.Get("sslmode"); mode != "" {
		env = append(env, "PGSSLMODE="+mode)
	}

	return args, env, nil
}

// mysqlColumnStatistics and mysqlGTIDs are the mysqldump options that a
// client which doesn't know them rejects, such as MariaDB's.
const (
	mysqlColumnStatistics = "--column-statistics=0"
	mysqlGTIDs            = "--set-gtid-purged=OFF"
)

func (d *DB) dumpMySQL(ctx context.Context, migrationData bool) ([]byte, error) {
	options, database, err := d.mysqlOptions()
	if err != nil {
		return nil, err
	}
	defer os.Remove(options)

	base := []string{"--defaults-extra-file=" + options, "--no-tablespaces", "--skip-add-locks", "--skip-comments", "--skip-set-charset", "--tz-utc", mysqlColumnStatistics}
	if d.dialect != MariaDB {
		base = append(base, mysqlGTIDs)
	}
	base = append(base, database)

	// mysqldump retries without each option that the client rejects.
	client := d.mysqlClient("mysqldump")
	mysqldump := func(args ...string) ([]byte, error) {
		for {
			out, err := run(ctx, client, slices.Concat(base, args), nil, nil)
			message := fmt.Sprint(err)
			switch {
			case err != nil && slices.Contains(base, mysqlColumnStatistics) && (strings.Contains(message, "column-statistics") || strings.Contains(message, "column_statistics")):
				base = slices.DeleteFunc(base, func(arg string) bool { return arg == mysqlColumnStatistics })
			case err != nil && slices.Contains(base, mysqlGTIDs) && strings.Contains(message, "set-gtid-purged"):
				base = slices.DeleteFunc(base, func(arg string) bool { return arg == mysqlGTIDs })
			default:
				return out, err
			}
		}
	}

	dump, err := mysqldump("--routines", "--no-data")
	if err != nil {
		return nil, err
	}
	dump = regexp.MustCompile(`(?i)\s+AUTO_INCREMENT=[0-9]+`).ReplaceAll(dump, nil)
	if !migrationData {
		return dump, nil
	}
	data, err := mysqldump(migrationsTable, "--no-create-info", "--skip-extended-insert", "--skip-routines", "--compact", "--complete-insert")

	return append(dump, data...), err
}

// mysqlClient returns the name of the MySQL command-line client that runs on
// the connection, such as mysqldump. On MariaDB, it's MariaDB's name for the
// client, such as mariadb-dump, since MariaDB 11 installs the MySQL names
// only through an optional package, unless only the MySQL name is installed.
func (d *DB) mysqlClient(name string) string {
	if d.dialect != MariaDB {
		return name
	}
	mariadb := mariadbClients[name]
	if _, err := exec.LookPath(mariadb); err != nil {
		if _, err := exec.LookPath(name); err == nil {
			return name
		}
	}

	return mariadb
}

// mariadbClients maps the MySQL command-line clients to MariaDB's names.
var mariadbClients = map[string]string{
	"mysqldump": "mariadb-dump",
	"mysql":     "mariadb",
}

// mysqlOptions writes the connection's credentials to a temporary option
// file that only its owner can read, for the MySQL or MariaDB client to read
// with --defaults-extra-file, and returns its path and the database's name.
// The caller removes the file.
func (d *DB) mysqlOptions() (path, database string, err error) {
	u, err := url.Parse(d.url)
	if err != nil {
		return "", "", fmt.Errorf("db: the database URL isn't valid: %w", errors.Unwrap(err))
	}
	user, password := "", ""
	if u.User != nil {
		user = u.User.Username()
		password, _ = u.User.Password()
	}

	// Go's MySQL driver connects over TCP, so the client does too, even
	// to localhost.
	options := fmt.Sprintf("[client]\nprotocol=tcp\nhost=%s\nport=%s\nuser=%s\npassword=%s\n",
		optionValue(cmp.Or(u.Hostname(), "127.0.0.1")), optionValue(cmp.Or(u.Port(), "3306")), optionValue(user), optionValue(password))

	file, err := os.CreateTemp("", "laravel-mysql-*.cnf")
	if err != nil {
		return "", "", err
	}
	_, err = file.WriteString(options)
	if err := errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", "", err
	}

	return file.Name(), strings.TrimPrefix(u.Path, "/"), nil
}

// optionValue quotes a value for a MySQL option file.
func optionValue(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

func (d *DB) dumpSQLite(ctx context.Context, migrationData bool) ([]byte, error) {
	path, memory := d.sqlitePath()
	if memory {
		return nil, errors.New("db: sqlite3 can't open an in-memory database, so it can't dump one")
	}

	schema, err := run(ctx, "sqlite3", []string{path, ".schema --indent"}, nil, nil)
	if err != nil {
		return nil, err
	}
	schema = regexp.MustCompile(`(?is)CREATE TABLE sqlite_.+?\);[\r\n]+`).ReplaceAll(schema, nil)

	// The virtual tables create their shadow tables themselves.
	shadows, err := d.Select[string](ctx, "select name from pragma_table_list where schema = 'main' and type = 'shadow'")
	if err != nil {
		return nil, err
	}
	for _, name := range shadows {
		schema = regexp.MustCompile(`(?m)^CREATE TABLE IF NOT EXISTS (['"])`+regexp.QuoteMeta(name)+`['"][^;]*;\r?\n`).ReplaceAll(schema, nil)
	}
	dump := append(schema, '\n')
	if !migrationData {
		return dump, nil
	}

	data, err := run(ctx, "sqlite3", []string{path, ".dump '" + migrationsTable + "'"}, nil, nil)
	if err != nil {
		return nil, err
	}
	insert := regexp.MustCompile(`(?i)^\s*(--|INSERT\s)`)
	for line := range strings.Lines(string(data)) {
		if insert.MatchString(line) {
			dump = append(dump, strings.TrimRight(line, "\r\n")+"\n"...)
		}
	}

	return dump, nil
}

// sqlitePath returns the path of the SQLite database file, resolved as the
// driver resolves it, or reports that the database is in memory.
func (d *DB) sqlitePath() (path string, memory bool) {
	rest := strings.TrimPrefix(strings.TrimPrefix(d.url, "sqlite:"), "//")
	path, _, _ = strings.Cut(rest, "?")
	if path == ":memory:" {
		return "", true
	}
	if !filepath.IsAbs(path) && d.basePath != "" {
		path = filepath.Join(d.basePath, path)
	}

	return path, false
}

// clients names the package that installs each command-line client.
var clients = map[string]string{
	"pg_dump":      "PostgreSQL's client, such as the `postgresql-client` package",
	"pg_restore":   "PostgreSQL's client, such as the `postgresql-client` package",
	"psql":         "PostgreSQL's client, such as the `postgresql-client` package",
	"mysqldump":    "the MySQL or MariaDB client, such as the `mysql-client` package",
	"mysql":        "the MySQL or MariaDB client, such as the `mysql-client` package",
	"mariadb-dump": "MariaDB's client, such as the `mariadb-client` package",
	"mariadb":      "MariaDB's client, such as the `mariadb-client` package",
	"sqlite3":      "the `sqlite3` package",
}

// run runs a database's command-line client with stdin as its input, and
// returns its output.
func run(ctx context.Context, client string, args, env []string, stdin []byte) ([]byte, error) {
	path, err := exec.LookPath(client)
	if err != nil {
		return nil, fmt.Errorf("db: schema dumps need `%s`, which isn't installed; install %s", client, clients[client])
	}

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("db: `%s` failed: %s", client, cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
	}

	return stdout.Bytes(), nil
}
