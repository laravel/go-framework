package laraveltest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
)

// RefreshDatabase gives the client a database that the application's
// migrations built, inside a transaction that is never committed, so the
// test's writes disappear when it ends:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase)
//
// The database is a numbered copy of a test database beside the one
// DATABASE_URL names, in the process's environment or the .env file:
// postgres://127.0.0.1/laravel tests on laravel_test_1. Each test binary
// claims a copy that no other running binary holds, so packages that run
// their tests at once each have their own, and RefreshDatabase creates the
// copies it needs, so the URL's user needs permission to create databases.
// The copies stay between runs. A binary claims the copy its package used
// last when it's free, and rebuilds it with every migration only when the
// binary has changed since, so an edited migration applies on the next run.
//
// A URL that options.Config sets is used as it is, without copies: its
// migrations run once per test binary, and only the pending ones. On SQLite,
// each client gets a new database in memory, and the migrations run for
// each client.
//
// The application's requests, client.Context(), client.Seed,
// client.Attempt, and the client's database assertions all use the
// client's transaction, and a db.Transaction is a savepoint in it. So does
// db.Outside, which can't leave the test's transaction. A statement that fails, such as an insert that breaks a
// unique index, fails alone, and the test's later statements run as they
// would outside a test.
//
// Rows the client writes aren't visible to other connections, including
// another client's in the same test. Tests that run in parallel each have a
// transaction of their own, so a test that inserts a unique value that a
// running test has already inserted waits for that test to end.
var RefreshDatabase Option = refreshDatabase{}

type refreshDatabase struct{}

// Install does nothing: New refreshes the database itself, with the
// test's SeedOnce seeders.
func (refreshDatabase) Install(testing.TB, *laravel.Options) {}

// SeedOnce seeds each copy of the test database that [RefreshDatabase]
// rebuilds, right after its migrations, with the application's seeders
// called names, or every seeder when names is empty, as db:seed does:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.RefreshDatabase, laraveltest.SeedOnce("roles"))
//
// The seeded rows are committed, so every test starts with them, and like
// the migrations, the seeders run again when the test binary changes. They
// run on the application that the options New was given describe, without
// the test's other options, such as its fakes.
//
// A test binary seeds its copy once, so give every test of a package the
// same SeedOnce, such as in tests.New. A test whose seeders differ from an
// earlier test's fails.
//
// With a URL that options.Config sets, and on SQLite, the seeders run in
// each test's transaction instead.
func SeedOnce(names ...string) Option {
	return &seedOnce{names}
}

type seedOnce struct {
	names []string
}

// Install does nothing: New hands the seeders to RefreshDatabase.
func (*seedOnce) Install(testing.TB, *laravel.Options) {}

// String describes the seeders for a failure message, and for the build
// that records them in a copy.
func (s *seedOnce) String() string {
	switch {
	case s == nil:
		return "no seeders"
	case len(s.names) == 0:
		return "every seeder"
	}

	return "`" + strings.Join(s.names, "`, `") + "`"
}

// seeding is how New refreshes a test's database: with the test's SeedOnce
// seeders, on the application that options describe.
type seeding struct {
	once    *seedOnce
	options laravel.Options
}

// seedingOf returns how the options of a test refresh its database, or nil
// when none of them is RefreshDatabase.
func seedingOf(t testing.TB, options laravel.Options, with []Option) *seeding {
	t.Helper()

	var s *seeding
	var once *seedOnce
	for _, option := range with {
		switch option := option.(type) {
		case refreshDatabase:
			s = &seeding{options: options}
		case *seedOnce:
			once = option
		}
	}
	if s == nil {
		if once != nil {
			t.Fatal("laraveltest: SeedOnce seeds the test database, so pass RefreshDatabase too")
		}

		return nil
	}
	s.once = once

	return s
}

// refresh gives the options a test database in a transaction, and reports
// whether the seeders seeded the database once, rather than for this test.
func refresh(t testing.TB, options *laravel.Options, seeds *seeding) (seededOnce bool) {
	t.Helper()

	databaseURL, given := testDatabaseURL(t, options)
	// The migrations include the packages', which the application adds
	// itself once it is built.
	migrations, err := laravel.Migrations(*options)
	if err != nil {
		t.Fatal(err)
	}
	withPackages := *options
	withPackages.Migrations = migrations

	sqlite := strings.HasPrefix(databaseURL, "sqlite:")
	switch {
	case sqlite:
		// An in-memory database lives as long as its pool, so the client's
		// own pool migrates it below.
	case given:
		err = migrateOnce(databaseURL, &withPackages)
	default:
		databaseURL, err = claimCopy(databaseURL, &withPackages, seeds)
		seededOnce = true
	}
	if err != nil {
		t.Fatalf("laraveltest: preparing the test database: %v", err)
	}

	cfg := *options.Config
	cfg.Database.URL = databaseURL
	options.Config = &cfg

	conn, err := db.Open(db.Config{URL: databaseURL, Logger: options.Logger, Listener: options.QueryListener, StatementSavepoints: true}, options.Drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if sqlite {
		if _, err := (db.Migrator{DB: conn, Migrations: migrations}).Migrate(migrationContext(options.Config, conn)); err != nil {
			t.Fatalf("laraveltest: migrating the test database: %v", err)
		}
	}

	// The transaction outlives the test's context, which ends before the
	// cleanup that rolls it back.
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	// The test never commits, so the application's own transactions,
	// which are savepoints, count as committed once they're released.
	options.DB = tx.AsCommitted()

	return seededOnce
}

// testDatabaseURL returns the URL of the test database, and whether
// options.Config gave it.
func testDatabaseURL(t testing.TB, options *laravel.Options) (string, bool) {
	t.Helper()

	given := options.Config.Database.URL
	if given == "" {
		given = config.ReadEnv(config.Root()).String("DATABASE_URL", "")
	}

	switch {
	case given == "":
		t.Fatal("laraveltest: RefreshDatabase needs a database: set DATABASE_URL, such as postgres://postgres@127.0.0.1/laravel, and tests use laravel_test_1")
	case strings.HasPrefix(strings.ToLower(given), "sqlite:"):
		return "sqlite::memory:", false
	case options.Config.Database.URL != "":
		return given, true
	}

	u, err := url.Parse(given)
	if err != nil {
		t.Fatalf("laraveltest: DATABASE_URL isn't a URL: %v", err)
	}
	// Without a name, the server would pick a database, such as the
	// development one.
	switch name := strings.TrimPrefix(u.Path, "/"); {
	case name == "":
		t.Fatalf("laraveltest: DATABASE_URL names no database, so RefreshDatabase can't name a test database beside it: add one, such as postgres://postgres@127.0.0.1/laravel")
	case !strings.HasSuffix(name, "_test"):
		u.Path = "/" + name + "_test"
	}

	return u.String(), false
}

// prepared holds each test database's setup, which runs once per test
// binary. Tests in a binary share nothing else.
var prepared sync.Map

type setup struct {
	once sync.Once
	// url is the copy of the test database that the binary claimed.
	url string
	// holder keeps the claimed copy's lock until the binary exits.
	holder *db.DB
	// seeded describes the seeders that seeded the copy.
	seeded string
	err    error
}

func once(key string, run func(s *setup)) *setup {
	value, _ := prepared.LoadOrStore(key, &setup{})
	s := value.(*setup)
	s.once.Do(func() {
		setups <- func() { run(s) }
		<-setupDone
	})

	return s
}

// setups runs each binary's setup on a goroutine that init starts, outside
// any synctest bubble. The first test to need a database may run in a
// bubble, and a pool opened in a bubble belongs to it: the pool that holds
// the claimed copy outlives the test, and the bubble would deadlock waiting
// for its goroutines. Both channels are made outside the bubbles too, which
// lets a bubbled test send on them.
var (
	setups    = make(chan func())
	setupDone = make(chan struct{})
)

func init() {
	go func() {
		for run := range setups {
			run()
			setupDone <- struct{}{}
		}
	}()
}

// migrateOnce runs the pending migrations on the database at databaseURL
// the first time a test of the binary needs it.
func migrateOnce(databaseURL string, options *laravel.Options) error {
	return once(databaseURL, func(s *setup) {
		conn, err := db.Open(db.Config{URL: databaseURL}, options.Drivers...)
		if err != nil {
			s.err = err
			return
		}
		defer conn.Close()
		s.err = migrate(migrationContext(options.Config, conn), db.Migrator{DB: conn, Migrations: options.Migrations}, databaseURL, options.Drivers)
	}).err
}

// migrationScope lets migrations run by laraveltest read config.From(ctx)
// and db.From(ctx) before the full application is built.
type migrationScope struct {
	cfg *config.Config
	db  *db.DB
}

func (s migrationScope) Config() *config.Config { return s.cfg }
func (s migrationScope) DB() *db.DB             { return s.db }

func migrationContext(cfg *config.Config, conn *db.DB) context.Context {
	if cfg == nil {
		cfg = config.Default()
	}

	return scope.With(context.Background(), migrationScope{cfg: cfg, db: conn})
}

// migrate runs the pending migrations, creating the database first when it
// doesn't exist.
func migrate(ctx context.Context, migrator db.Migrator, databaseURL string, drivers []db.Driver) error {
	_, err := migrator.Migrate(ctx)
	if db.FailureOf(err) != db.MissingDatabase {
		return err
	}
	if err := db.CreateDatabase(ctx, db.Config{URL: databaseURL}, drivers...); err != nil {
		return err
	}
	_, err = migrator.Migrate(ctx)

	return err
}

// maxCopies is the most copies of a test database that RefreshDatabase
// tries, more than the packages go test runs at once on most machines.
const maxCopies = 64

// claimCopy returns the URL of the copy of the test database at base that
// this binary holds, claiming it the first time, and rebuilding it unless
// this binary built it.
func claimCopy(base string, options *laravel.Options, seeds *seeding) (string, error) {
	seeded := seeds.once.String()
	s := once(base, func(s *setup) {
		ctx := context.Background()
		s.seeded = seeded
		want, err := thisBuild()
		if err != nil {
			s.err = err
			return
		}
		want.Seeders = seeded

		var current bool
		s.url, s.holder, current, s.err = claim(ctx, base, want, options.Drivers)
		if s.err == nil && !current {
			s.err = rebuild(ctx, s.url, options, seeds, want)
		}
	})
	if s.err == nil && s.seeded != seeded {
		return "", fmt.Errorf("this test seeds the database once with %s, but an earlier test of the package seeded it with %s; give every test of a package the same SeedOnce, such as in tests.New", seeded, s.seeded)
	}

	return s.url, s.err
}

// claim holds a copy of the test database at base: the copy that this
// binary's package built last, when no other binary holds it, or else the
// first free copy, which it creates when every copy is held. It reports
// whether the copy is current, which it is when the same binary built it
// with the same seeders.
func claim(ctx context.Context, base string, want build, drivers []db.Driver) (copyURL string, holder *db.DB, current bool, err error) {
	for n := 1; n <= maxCopies; n++ {
		copyURL := numbered(base, n)
		holder, err := hold(ctx, copyURL, drivers)
		if db.FailureOf(err) == db.MissingDatabase {
			break
		}
		if err != nil {
			return "", nil, false, err
		}
		if holder == nil {
			continue
		}
		last, err := lastBuild(ctx, holder)
		if err != nil {
			_ = holder.Close()
			return "", nil, false, err
		}
		if last.Package == want.Package {
			return copyURL, holder, last == want, nil
		}
		_ = holder.Close()
	}

	for n := 1; n <= maxCopies; n++ {
		copyURL := numbered(base, n)
		holder, err := hold(ctx, copyURL, drivers)
		if db.FailureOf(err) == db.MissingDatabase {
			if err := db.CreateDatabase(ctx, db.Config{URL: copyURL}, drivers...); err != nil {
				return "", nil, false, err
			}
			holder, err = hold(ctx, copyURL, drivers)
		}
		if err != nil {
			return "", nil, false, err
		}
		if holder != nil {
			return copyURL, holder, false, nil
		}
	}

	return "", nil, false, fmt.Errorf("other test binaries hold every copy of the test database, up to %s", numbered(base, maxCopies))
}

// numbered returns the URL of the nth copy of the database at base, such as
// laravel_test_1.
func numbered(base string, n int) string {
	u, _ := url.Parse(base)
	u.Path = fmt.Sprintf("%s_%d", u.Path, n)

	return u.String()
}

// hold takes the lock that marks a copy as claimed, on a connection that
// stays open until the binary exits, when the server releases the lock. It
// returns nil when another binary holds the copy.
func hold(ctx context.Context, copyURL string, drivers []db.Driver) (*db.DB, error) {
	holder, err := db.Open(db.Config{URL: copyURL, MaxConnections: 1}, drivers...)
	if err != nil {
		return nil, err
	}

	var claimed bool
	switch holder.Dialect() {
	case db.Postgres:
		// Advisory locks belong to the database they're taken in.
		err = holder.SelectOne(ctx, &claimed, fmt.Sprintf("select pg_try_advisory_lock(%d)", copyLock))
	default:
		// Named locks are server-wide, so the name includes the database.
		err = holder.SelectOne(ctx, &claimed, "select get_lock(left(concat('laraveltest:', database()), 64), 0) = 1")
	}
	if err != nil || !claimed {
		_ = holder.Close()
		return nil, err
	}

	return holder, nil
}

// copyLock is the advisory lock that marks a copy as claimed: "laratest" in
// ASCII.
const copyLock = 0x6c61726174657374

// A build records what built a copy of the test database, in the copy's
// laraveltest_build table: the test binary's package, a hash of the binary,
// and the seeders that seeded it.
type build struct {
	Package string `db:"package"`
	Binary  string `db:"binary_sha256"`
	Seeders string `db:"seeders"`
}

const buildTable = "laraveltest_build"

// thisBuild returns the build of the running test binary, without its
// seeders.
var thisBuild = sync.OnceValues(func() (build, error) {
	var b build
	if info, ok := debug.ReadBuildInfo(); ok {
		b.Package = info.Path
	}
	path, err := os.Executable()
	if err != nil {
		return b, err
	}
	binary, err := os.Open(path)
	if err != nil {
		return b, err
	}
	defer binary.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, binary); err != nil {
		return b, err
	}
	b.Binary = hex.EncodeToString(hash.Sum(nil))

	return b, nil
})

// lastBuild returns the build that last built the copy conn is connected
// to, which is empty when the copy is new or a rebuild didn't finish.
func lastBuild(ctx context.Context, conn *db.DB) (build, error) {
	has, err := conn.Schema().HasTable(ctx, buildTable)
	if err != nil || !has {
		return build{}, err
	}
	var builds []build
	if err := conn.Select(ctx, &builds, "select package, binary_sha256, seeders from "+buildTable); err != nil || len(builds) != 1 {
		return build{}, err
	}

	return builds[0], nil
}

// rebuild drops every table of the copy, runs every migration and the
// SeedOnce seeders, and then records the build, so a rebuild that fails
// partway runs again.
func rebuild(ctx context.Context, copyURL string, options *laravel.Options, seeds *seeding, built build) error {
	conn, err := db.Open(db.Config{URL: copyURL}, options.Drivers...)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := (db.Migrator{DB: conn, Migrations: options.Migrations}).Fresh(migrationContext(options.Config, conn)); err != nil {
		return err
	}
	if seeds.once != nil {
		if err := seedCopy(ctx, copyURL, seeds); err != nil {
			return err
		}
	}
	err = conn.Schema().Create(ctx, buildTable, func(table *db.Blueprint) {
		table.String("package")
		table.String("binary_sha256")
		table.Text("seeders")
	})
	if err != nil {
		return err
	}

	return db.Table(buildTable).On(conn).Insert(ctx, db.Values{"package": built.Package, "binary_sha256": built.Binary, "seeders": built.Seeders})
}

// seedCopy runs the SeedOnce seeders on the copy, with an application that
// the test's options describe, and commits their rows.
func seedCopy(ctx context.Context, copyURL string, seeds *seeding) error {
	options := seeds.options
	cfg := *options.Config
	cfg.Database.URL = copyURL
	options.Config = &cfg

	app, err := laravel.New(options)
	if err != nil {
		return err
	}
	defer app.Close()

	return db.Transaction(app.Context(ctx), func(ctx context.Context) error {
		return app.Seed(ctx, seeds.once.names...)
	})
}

// AssertDatabaseHas asserts that a row of the table has every one of the
// values. A nil value matches NULL. A failure shows the table's first five
// rows.
func (c *Client) AssertDatabaseHas(table string, values db.Values) *Client {
	c.t.Helper()

	if c.count(table, values) == 0 {
		c.t.Errorf("no row in %s has %s\n%s", table, describe(values), c.rows(table))
	}

	return c
}

// AssertDatabaseMissing asserts that no row of the table has every one of
// the values.
func (c *Client) AssertDatabaseMissing(table string, values db.Values) *Client {
	c.t.Helper()

	if n := c.count(table, values); n > 0 {
		c.t.Errorf("%d rows in %s have %s, want none\n%s", n, table, describe(values), c.rows(table))
	}

	return c
}

// AssertDatabaseCount asserts that the table has exactly count rows.
func (c *Client) AssertDatabaseCount(table string, count int) *Client {
	c.t.Helper()

	if n := c.count(table, nil); n != count {
		c.t.Errorf("%s has %d rows, want %d", table, n, count)
	}

	return c
}

// AssertDatabaseEmpty asserts that the table has no rows.
func (c *Client) AssertDatabaseEmpty(table string) *Client {
	c.t.Helper()

	if n := c.count(table, nil); n > 0 {
		c.t.Errorf("%s has %d rows, want none\n%s", table, n, c.rows(table))
	}

	return c
}

// OnConnection returns a client whose database assertions and [Client.Context]
// use the application's database connection named name, one of
// config.Database.Connections, in place of the default:
//
//	client.OnConnection("reporting").AssertDatabaseCount("audits", 1)
//
// Its requests are the client's own, so handlers still query the
// connections they choose. [RefreshDatabase] runs only the default
// connection in the test's transaction.
func (c *Client) OnConnection(name string) *Client {
	clone := *c
	clone.contexts = append(slices.Clip(c.contexts), func(ctx context.Context) context.Context {
		return db.Connection(ctx, name)
	})

	return &clone
}

// Seed runs the application's seeders called names, or every seeder when
// names is empty, as db:seed does, in the client's transaction, so their
// rows disappear when the test ends:
//
//	client.Seed("posts").Get("/archive").AssertSee("Archive")
//
// Seed needs [RefreshDatabase], so a test can't write seed data to your
// development database. A seeder that fails fails the test.
func (c *Client) Seed(names ...string) *Client {
	c.t.Helper()

	if !db.From(c.Context()).InTransaction() {
		c.t.Fatal("laraveltest: Seed needs RefreshDatabase, so a test can't write seed data to your development database")
	}
	if err := c.app.Seed(c.Context(), names...); err != nil {
		c.t.Fatalf("laraveltest: %v", err)
	}

	return c
}

func (c *Client) count(table string, values db.Values) int {
	c.t.Helper()

	query := db.Table(table)
	for column, value := range values {
		query = query.Where(column, "=", value)
	}
	n, err := query.Count(c.Context())
	if err != nil {
		c.t.Fatalf("counting the rows of %s: %v", table, err)
	}

	return n
}

// rows describes up to five of the table's rows, for a failure message.
func (c *Client) rows(table string) string {
	ctx := c.Context()
	sql, args, err := db.Table(table).Limit(5).ToSQL(ctx)
	if err != nil {
		return ""
	}
	rows, err := db.From(ctx).QueryContext(ctx, sql, args...)
	if err != nil {
		return "the table couldn't be read: " + err.Error()
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return ""
	}
	var lines []string
	for rows.Next() {
		cells := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range cells {
			pointers[i] = &cells[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return ""
		}
		row := db.Values{}
		for i, column := range columns {
			row[column] = cells[i]
		}
		lines = append(lines, "  "+describe(row))
	}
	if len(lines) == 0 {
		return "the table is empty"
	}

	return "its first rows are:\n" + strings.Join(lines, "\n")
}

// describe writes values as column=value pairs in column order.
func describe(values db.Values) string {
	columns := slices.Sorted(maps.Keys(values))

	pairs := make([]string, len(columns))
	for i, column := range columns {
		value := values[column]
		switch v := value.(type) {
		case nil:
			value = "NULL"
		case []byte:
			value = string(v)
		}
		pairs[i] = fmt.Sprintf("%s=%v", column, value)
	}

	return strings.Join(pairs, " ")
}
