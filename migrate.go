package laravel

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/str"
)

// errCancelled is a command that someone declined at its prompt. It exits
// with status 1 and prints nothing more.
var errCancelled = console.Exit(1)

// migrationsDir is where make:migration writes migrations, relative to the
// application's base path.
var migrationsDir = filepath.Join("database", "migrations")

type migrateCommand struct {
	app *App

	// fresh drops every table first, as migrate:fresh.
	fresh            bool
	force, seed      bool
	database, seeder string
}

func (m *migrateCommand) Name() string {
	if m.fresh {
		return "migrate:fresh"
	}

	return "migrate"
}

func (m *migrateCommand) Description() string {
	if m.fresh {
		return "Drop all tables and run every migration"
	}

	return "Run the database migrations"
}

func (m *migrateCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&m.force, "force", false, "Run without asking in production, and create a missing database")
	flags.StringVar(&m.database, "database", "", "Migrate the connection with this `name`, instead of the default database")
	flags.BoolVar(&m.seed, "seed", false, "Run the seeders after migrating")
	flags.StringVar(&m.seeder, "seeder", "", "Run the seeder with this `name` after migrating")
}

// Run runs the pending migrations, or with --fresh, drops every table and
// runs every migration, then runs the seeders that --seed or --seeder
// asks for.
func (m *migrateCommand) Run(ctx context.Context, c *console.Console) error {
	target, err := m.app.migrationTarget(m.database)
	if err != nil {
		return err
	}
	seed, seeders := m.seed, m.app.seeders
	if m.seeder != "" {
		// Check the name before migrating, so a typo doesn't leave the
		// database migrated but unseeded.
		if seeders, err = m.app.seeder(m.seeder); err != nil {
			return err
		}
		seed = true
	}
	if err := m.app.confirmInProduction(ctx, c, m.force); err != nil {
		return err
	}
	if err := m.app.createMissingDatabase(ctx, c, target, m.force); err != nil {
		return err
	}

	migrator := db.Migrator{
		DB:         target.conn,
		Migrations: m.app.migrations,
		Starting:   func(name string) { c.Step("Migrating `" + name + "`...") },
	}

	var ran int
	if m.fresh {
		c.Step("Dropping all tables...")
		ran, err = migrator.Fresh(ctx)
	} else {
		ran, err = migrator.Migrate(ctx)
	}

	switch {
	case err != nil:
		return err
	case ran == 0:
		c.Info("No pending migrations found.")
	case ran == 1:
		c.Success("1 migration ran.")
	default:
		c.Success(strconv.Itoa(ran) + " migrations ran.")
	}
	if seed {
		return m.app.runSeeders(ctx, c, target.conn, seeders)
	}

	return nil
}

type migrateStatusCommand struct {
	app *App

	database string
}

func (*migrateStatusCommand) Name() string        { return "migrate:status" }
func (*migrateStatusCommand) Description() string { return "Show whether each migration has run" }

func (m *migrateStatusCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&m.database, "database", "", "Read the connection with this `name`, instead of the default database")
}

func (m *migrateStatusCommand) Run(ctx context.Context, c *console.Console) error {
	return m.app.migrationStatus(ctx, c, m.database)
}

type makeMigrationCommand struct {
	app *App

	create, table string
}

func (*makeMigrationCommand) Name() string        { return "make:migration" }
func (*makeMigrationCommand) Description() string { return "Create a migration" }

func (*makeMigrationCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The migration's name: create_posts_table creates posts, and add_slug_to_posts_table changes it",
		Required:    true,
	}}
}

func (m *makeMigrationCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&m.create, "create", "", "The `table` the migration creates")
	flags.StringVar(&m.table, "table", "", "The `table` the migration changes")
}

func (m *makeMigrationCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeMigration(c, c.Args[0], m.create, m.table)
}

// A migrationTarget is the database that a migrate command runs on: the
// default database, or the connection that --database names.
type migrationTarget struct {
	conn *db.DB
	// url is the writer's URL, where a missing database is created.
	url string
	// connection is the connection's name: the one --database gives, the
	// configured default, or default.
	connection string
}

// migrationTarget returns the connection called name, or the default
// database when name is empty. A name that isn't a connection is an error,
// since it comes from the command line.
func (a *App) migrationTarget(name string) (migrationTarget, error) {
	if name == "" {
		database := a.Config().Database
		return migrationTarget{a.kernel.DB, cmp.Or(database.WriteURL, database.URL), cmp.Or(database.Default, "default")}, nil
	}
	connection, ok := a.Config().Database.Connections[name]
	if !ok {
		names := slices.Sorted(maps.Keys(a.Config().Database.Connections))
		if len(names) == 0 {
			return migrationTarget{}, fmt.Errorf("database connection `%s` isn't defined; add it to config.Database.Connections", name)
		}

		return migrationTarget{}, fmt.Errorf("database connection `%s` isn't defined; the connections are `%s`", name, strings.Join(names, "`, `"))
	}

	return migrationTarget{a.kernel.Connection(name), cmp.Or(connection.WriteURL, connection.URL), name}, nil
}

// confirmInProduction asks before a command changes a production database,
// unless it was given --force.
func (a *App) confirmInProduction(ctx context.Context, c *console.Console, force bool) error {
	if force || a.Config().App.Env != config.Production {
		return nil
	}

	c.Warn("The application is in production.")
	confirmed, err := c.Confirm(ctx, "Are you sure you want to run this command?", false)
	if err != nil {
		return err
	}
	if !confirmed {
		c.Info("Command cancelled.")

		return errCancelled
	}

	return nil
}

// createMissingDatabase offers to create the target's database when its
// server doesn't have it, as on a new machine. --force creates it without
// asking.
func (a *App) createMissingDatabase(ctx context.Context, c *console.Console, target migrationTarget, force bool) error {
	if _, err := target.conn.Exec(ctx, "select 1"); db.FailureOf(err) != db.MissingDatabase {
		// migrate reports any other failure when it connects.
		return nil
	}

	name := databaseName(target.url)
	if !force {
		if c.Input == nil {
			return fmt.Errorf("database `%s` doesn't exist on connection `%s`; use `--force` to create it", name, target.connection)
		}
		c.Warnf("Database `%s` doesn't exist on connection `%s`.", name, target.connection)
		create, err := c.Confirm(ctx, "Would you like to create it?", true)
		if err != nil {
			return err
		}
		if !create {
			c.Info("Command cancelled.")

			return errCancelled
		}
	}

	if err := db.CreateDatabase(ctx, db.Config{URL: target.url}, a.drivers...); err != nil {
		return err
	}
	c.Success("Database `" + name + "` created.")

	return nil
}

// databaseName returns the name of the database that a URL names.
func databaseName(databaseURL string) string {
	if u, err := url.Parse(databaseURL); err == nil {
		return strings.TrimPrefix(u.Path, "/")
	}

	return databaseURL
}

// migrationStatus lists each migration and whether it has run, then warns
// about migration files that the application doesn't list.
func (a *App) migrationStatus(ctx context.Context, c *console.Console, database string) error {
	target, err := a.migrationTarget(database)
	if err != nil {
		return err
	}
	statuses, err := db.Migrator{DB: target.conn, Migrations: a.migrations}.Status(ctx)
	if db.FailureOf(err) == db.MissingDatabase {
		return fmt.Errorf("database `%s` doesn't exist on connection `%s`; run `migrate` to create it", databaseName(target.url), target.connection)
	}
	if err != nil {
		return err
	}

	latest := ""
	for _, status := range statuses {
		if status.Batch > 0 {
			latest = max(latest, status.Name)
		}
	}

	rows := make([][]string, len(statuses))
	for i, status := range statuses {
		batch, label, tone := "", "Ran", console.Success
		switch {
		case status.Batch > 0 && !status.Registered:
			label, tone = "Ran, not registered", console.Warning
		case status.Batch == 0 && status.Name < latest:
			label, tone = "Pending, out of order", console.Warning
		case status.Batch == 0:
			label, tone = "Pending", console.Warning
		}
		if status.Batch > 0 {
			batch = strconv.Itoa(status.Batch)
		}
		rows[i] = []string{status.Name, batch, c.Paint(tone, label)}
	}

	if len(rows) == 0 {
		c.Info("No migrations found.")
	} else {
		table(c, []string{"Migration", "Batch", "Status"}, rows)
	}

	for _, name := range a.unlistedMigrations() {
		c.Warn("The migration in `" + filepath.ToSlash(filepath.Join(migrationsDir, name+".go")) + "` isn't in `All`, so `migrate` doesn't run it.")
	}

	return nil
}

// migrationFile matches the name of a file that make:migration writes.
var migrationFile = regexp.MustCompile(`^\d{4}_\d{2}_\d{2}_\d{6}_\w+\.go$`)

// unlistedMigrations returns the migrations in the application's migrations
// directory that it doesn't list. A server that has only the binary has no
// directory, and so none.
func (a *App) unlistedMigrations() []string {
	entries, err := os.ReadDir(filepath.Join(a.Config().App.BasePath, migrationsDir))
	if err != nil {
		return nil
	}

	var unlisted []string
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".go")
		listed := slices.ContainsFunc(a.migrations, func(m db.Migration) bool { return m.Name == name })
		if migrationFile.MatchString(entry.Name()) && !strings.HasSuffix(name, "_test") && !listed {
			unlisted = append(unlisted, name)
		}
	}

	return unlisted
}

// makeMigration writes a migration to the migrations directory and adds it
// to the All list in its migrations.go.
func (a *App) makeMigration(c *console.Console, name, create, table string) error {
	name = str.Snake(name)
	function := str.Camel(name)
	if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(name) || token.IsKeyword(function) {
		return fmt.Errorf("migration name `%s` needs to start with a letter and have only letters, digits, and underscores", name)
	}
	if strings.HasSuffix(name, "_test") {
		return fmt.Errorf("migration name `%s` can't end in `_test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	dir := filepath.Join(a.Config().App.BasePath, migrationsDir)
	existing, _ := filepath.Glob(filepath.Join(dir, "*_"+name+".go"))
	if len(existing) > 0 {
		return fmt.Errorf("a migration named `%s` already exists in `%s`", name, filepath.ToSlash(filepath.Join(migrationsDir, filepath.Base(existing[0]))))
	}

	migration := time.Now().UTC().Format("2006_01_02_150405") + "_" + name
	list, err := addToAll(
		filepath.Join(dir, "migrations.go"),
		filepath.ToSlash(filepath.Join(migrationsDir, "migrations.go")),
		fmt.Sprintf("{Name: %q, Run: %s},", migration, function),
		migrationsFile,
	)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, migration+".go")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(migrationStub(list.pkg, function, name, create, table))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.WriteFile(list.path, list.contents, 0o644); err != nil {
		return err
	}

	c.Success("Migration created at `" + filepath.ToSlash(filepath.Join(migrationsDir, migration+".go")) + "`.")

	return nil
}

// An allList is a Go file with an entry added to its All list.
type allList struct {
	path, pkg string
	contents  []byte
}

// addToAll returns the file at path with entry added to the end of its All
// list. When there's no file, it returns newFile, with the entry in place of
// %s. display is the file's path as messages show it.
func addToAll(path, display, entry, newFile string) (allList, error) {
	source, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		contents, err := format.Source(fmt.Appendf(nil, newFile, entry))
		if err != nil {
			panic("laravel: the stub for " + display + " doesn't parse: " + err.Error())
		}
		parsed, _ := parser.ParseFile(token.NewFileSet(), path, contents, parser.PackageClauseOnly)

		return allList{path: path, pkg: parsed.Name.Name, contents: contents}, nil
	}
	if err != nil {
		return allList{}, err
	}

	parsed, err := parser.ParseFile(token.NewFileSet(), path, source, parser.ParseComments)
	if err != nil {
		return allList{}, fmt.Errorf("`%s` can't be read: %w", display, err)
	}

	list := findAll(parsed)
	if list == nil {
		return allList{}, fmt.Errorf("`%s` has no `All` list to add to", display)
	}

	at := int(list.Rbrace - parsed.FileStart)
	if source[at-1] != '\n' {
		entry = "\n" + entry
	}
	edited := slices.Concat(source[:at], []byte(entry+"\n"), source[at:])
	contents, err := format.Source(edited)
	if err != nil {
		return allList{}, fmt.Errorf("`%s` can't be formatted: %w", display, err)
	}

	return allList{path: path, pkg: parsed.Name.Name, contents: contents}, nil
}

// findAll returns the list that var All is set to.
func findAll(file *ast.File) *ast.CompositeLit {
	for _, decl := range file.Decls {
		decl, ok := decl.(*ast.GenDecl)
		if !ok || decl.Tok != token.VAR {
			continue
		}
		for _, spec := range decl.Specs {
			spec := spec.(*ast.ValueSpec)
			for i, name := range spec.Names {
				if name.Name != "All" || i >= len(spec.Values) {
					continue
				}
				if list, ok := spec.Values[i].(*ast.CompositeLit); ok {
					return list
				}
			}
		}
	}

	return nil
}

// migrationsFile is a new migrations.go, with %s for its first entry.
const migrationsFile = `// Package migrations holds the application's database migrations.
// make:migration writes each one and adds it to All.
package migrations

import "go.laravel.com/db"

// All are the application's migrations, which migrate runs in name order.
var All = []db.Migration{
	%s
}
`

// migrationStub returns a new migration's source. Its name says what it
// starts with: create_posts_table starts by creating posts, and
// add_slug_to_posts_table starts by changing posts. --create and --table
// name the table instead.
func migrationStub(pkg, function, name, create, table string) []byte {
	if create == "" && table == "" {
		if match := regexp.MustCompile(`^create_(\w+?)(_table)?$`).FindStringSubmatch(name); match != nil {
			create = match[1]
		} else if match := regexp.MustCompile(`^.+_(?:to|from|in)_(\w+?)(_table)?$`).FindStringSubmatch(name); match != nil {
			table = match[1]
		}
	}

	imports := "import \"context\""
	body := "return nil"
	switch {
	case create != "":
		body = fmt.Sprintf("return schema.Create(ctx, %q, func(table *schema.Blueprint) {\ntable.ID()\ntable.Timestamps()\n})", create)
	case table != "":
		body = fmt.Sprintf("return schema.Alter(ctx, %q, func(table *schema.Blueprint) {\n})", table)
	}
	if body != "return nil" {
		imports = "import (\n\"context\"\n\n\"go.laravel.com/schema\"\n)"
	}

	var source bytes.Buffer
	fmt.Fprintf(&source, "package %s\n\n%s\n\n", pkg, imports)
	fmt.Fprintf(&source, "func %s(ctx context.Context) error {\n%s\n}\n", function, body)
	formatted, err := format.Source(source.Bytes())
	if err != nil {
		panic("laravel: the migration stub doesn't parse: " + err.Error())
	}

	return formatted
}
