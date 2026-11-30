package laravel

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
)

// seeded replaces the time db:seed prints after each seeder with <time>.
func seeded(stdout string) string {
	return regexp.MustCompile(`  \d+\.\d+m?s\n`).ReplaceAllString(stdout, "  <time>\n")
}

func insertUser(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		return db.Table("users").Insert(ctx, db.Values{"name": name})
	}
}

var userTable = db.Migration{Name: "2026_11_10_120000_create_users_table", Run: func(ctx context.Context) error {
	return db.From(ctx).Schema().Create(ctx, "users", func(table *db.Blueprint) {
		table.ID()
		table.String("name").Unique()
	})
}}

// seedingApp returns an application rooted at dir with a users table and
// the seeders, on a SQLite database, with a reporting connection beside it.
func seedingApp(t *testing.T, dir string, env config.Environment, seeders []Seeder, packages ...Package) *App {
	t.Helper()

	cfg := config.Default()
	cfg.App.Env = env
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	cfg.App.BasePath = dir
	cfg.Database.URL = "sqlite:" + filepath.Join(dir, "database.sqlite")
	cfg.Database.Connections = map[string]config.Connection{"reporting": {URL: "sqlite:" + filepath.Join(dir, "reporting.sqlite")}}
	app, err := New(Options{Config: cfg, Drivers: []db.Driver{sqlite.Driver}, Migrations: []db.Migration{userTable}, Seeders: seeders, Packages: packages})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	return app
}

func userNames(t *testing.T, ctx context.Context) []string {
	t.Helper()

	names, err := db.Table("users").OrderBy("id").Pluck[string](ctx, "name")
	if err != nil {
		t.Fatal(err)
	}

	return names
}

func TestDBSeedRunsTheSeedersInOrder(t *testing.T) {
	seeders := []Seeder{{Name: "admins", Run: insertUser("Taylor")}, {Name: "members", Run: insertUser("Abigail")}}
	app := seedingApp(t, t.TempDir(), config.Local, seeders)
	if _, _, err := runCommand(t, app, "migrate"); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := runCommand(t, app, "db:seed")
	if want := "admins  <time>\nmembers  <time>\nDatabase seeded.\n"; err != nil || seeded(stderr) != want {
		t.Errorf("db:seed printed %q with error %v, want %q", stderr, err, want)
	}
	if names := userNames(t, app.Context(t.Context())); strings.Join(names, ",") != "Taylor,Abigail" {
		t.Errorf("db:seed wrote the users %v, want Taylor then Abigail", names)
	}

	if _, stderr, err := runCommand(t, app, "db:seed", "members"); exitCode(err) != 1 || !strings.HasPrefix(seeded(stderr), "members failed  <time>\n") || !strings.Contains(stderr, "UNIQUE") {
		t.Errorf("db:seed members again printed %q and returned %v, want the failure and the unique violation", stderr, err)
	}
	_, _, err = runCommand(t, app, "db:seed", "guests")
	if err == nil || err.Error() != "seeder `guests` isn't defined; the seeders are `admins`, `members`" {
		t.Errorf("db:seed guests failed with %v", err)
	}
}

func TestMigrateSeederRunsOneSeederAfterMigrating(t *testing.T) {
	seeders := []Seeder{{Name: "admins", Run: insertUser("Taylor")}, {Name: "members", Run: insertUser("Abigail")}}
	app := seedingApp(t, t.TempDir(), config.Local, seeders)

	_, _, err := runCommand(t, app, "migrate", "--seeder", "guests")
	if err == nil || !strings.Contains(err.Error(), "seeder `guests` isn't defined") {
		t.Errorf("migrate --seeder guests failed with %v, want the missing seeder", err)
	}
	if has, err := db.From(app.Context(t.Context())).Schema().HasTable(t.Context(), "users"); err != nil || has {
		t.Errorf("a misspelled seeder migrated anyway: users exists = %t (%v)", has, err)
	}

	_, stderr, err := runCommand(t, app, "migrate:fresh", "--seeder", "members")
	if err != nil || !strings.HasSuffix(seeded(stderr), "members  <time>\nDatabase seeded.\n") {
		t.Errorf("migrate:fresh --seeder members printed %q (%v)", stderr, err)
	}
	if names := userNames(t, app.Context(t.Context())); strings.Join(names, ",") != "Abigail" {
		t.Errorf("--seeder members wrote the users %v, want Abigail alone", names)
	}
}

func TestASeederThatFailsKeepsNothingTheRunWrote(t *testing.T) {
	failed := errors.New("the import feed is down")
	seeders := []Seeder{
		{Name: "admins", Run: insertUser("Taylor")},
		{Name: "imports", Run: func(ctx context.Context) error {
			if err := insertUser("Imported")(ctx); err != nil {
				return err
			}
			return failed
		}},
	}
	app := seedingApp(t, t.TempDir(), config.Local, seeders)
	if _, _, err := runCommand(t, app, "migrate"); err != nil {
		t.Fatal(err)
	}

	if _, stderr, err := runCommand(t, app, "db:seed"); exitCode(err) != 1 || !strings.Contains(seeded(stderr), "imports failed  <time>\nthe import feed is down\n") {
		t.Errorf("db:seed printed %q and returned %v, want exit 1 with the seeder's error", stderr, err)
	}
	if names := userNames(t, app.Context(t.Context())); len(names) != 0 {
		t.Errorf("after a failed seeder, the users are %v, want none", names)
	}
}

func TestASeederRunsInTheApplicationsContext(t *testing.T) {
	seeders := []Seeder{{Name: "admins", Run: func(ctx context.Context) error {
		return insertUser(config.From(ctx).App.Name)(ctx)
	}}}
	app := seedingApp(t, t.TempDir(), config.Local, seeders)
	if _, _, err := runCommand(t, app, "migrate", "--seed"); err != nil {
		t.Fatal(err)
	}

	if names := userNames(t, app.Context(t.Context())); len(names) != 1 || names[0] != app.Config().App.Name {
		t.Errorf("the seeder wrote the users %v, want the application's name", names)
	}
}

func TestMigrateSeedsAfterMigrating(t *testing.T) {
	app := seedingApp(t, t.TempDir(), config.Local, []Seeder{{Name: "admins", Run: insertUser("Taylor")}})

	if _, stderr, err := runCommand(t, app, "migrate", "--seed"); err != nil || !strings.HasSuffix(seeded(stderr), "1 migration ran.\nadmins  <time>\nDatabase seeded.\n") {
		t.Errorf("migrate --seed printed %q with error %v", stderr, err)
	}
	// migrate:fresh drops the seeded rows, and --seed writes them again.
	if _, _, err := runCommand(t, app, "migrate:fresh", "--seed"); err != nil {
		t.Fatal(err)
	}
	if names := userNames(t, app.Context(t.Context())); strings.Join(names, ",") != "Taylor" {
		t.Errorf("after migrate:fresh --seed, the users are %v, want Taylor once", names)
	}

	// --database migrates and seeds the named connection only.
	if _, _, err := runCommand(t, app, "migrate", "--database", "reporting", "--seed"); err != nil {
		t.Fatal(err)
	}
	if names := userNames(t, db.Connection(app.Context(t.Context()), "reporting")); strings.Join(names, ",") != "Taylor" {
		t.Errorf("the reporting database's users are %v, want Taylor", names)
	}
	if _, stderr, err := runCommand(t, app, "db:seed", "--database", "reporting"); exitCode(err) != 1 || !strings.Contains(stderr, "UNIQUE") {
		t.Errorf("db:seed --database reporting printed %q and returned %v, want exit 1 with the unique violation of a second Taylor", stderr, err)
	}
}

func TestDBSeedAsksInProduction(t *testing.T) {
	app := seedingApp(t, t.TempDir(), config.Production, []Seeder{{Name: "admins", Run: insertUser("Taylor")}})
	if _, _, err := runCommand(t, app, "migrate", "--force"); err != nil {
		t.Fatal(err)
	}

	if _, stderr, err := answering(t, app, "n\n", "db:seed"); !errors.Is(err, errCancelled) || !strings.HasPrefix(stderr, "The application is in production.\n") {
		t.Errorf("declining printed %q and returned %v", stderr, err)
	}
	if names := userNames(t, app.Context(t.Context())); len(names) != 0 {
		t.Errorf("after declining, the users are %v, want none", names)
	}
	if _, _, err := runCommand(t, app, "db:seed", "--force"); err != nil || len(userNames(t, app.Context(t.Context()))) != 1 {
		t.Errorf("db:seed --force returned %v, want Taylor seeded", err)
	}
}

type seedingPackage []Seeder

func (p seedingPackage) Register(app *Registrar) error {
	app.Seeders(p...)

	return nil
}

func TestDBSeedRunsAPackagesSeedersFirstUnlessTheApplicationReplacesThem(t *testing.T) {
	billing := seedingPackage{{Name: "plans", Run: insertUser("Plan seeder")}, {Name: "admins", Run: insertUser("Package admin")}}
	app := seedingApp(t, t.TempDir(), config.Local, []Seeder{{Name: "admins", Run: insertUser("Taylor")}}, billing)
	if _, _, err := runCommand(t, app, "migrate"); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := runCommand(t, app, "db:seed")
	if want := "plans  <time>\nadmins  <time>\nDatabase seeded.\n"; err != nil || seeded(stderr) != want {
		t.Errorf("db:seed printed %q with error %v, want %q", stderr, err, want)
	}
	if names := userNames(t, app.Context(t.Context())); strings.Join(names, ",") != "Plan seeder,Taylor" {
		t.Errorf("db:seed wrote the users %v, want the package's plans, then the application's admins", names)
	}
}

func TestACalledSeederRunsOnceInEachRun(t *testing.T) {
	seeders := []Seeder{
		{Name: "admins", Run: insertUser("Taylor")},
		{Name: "members", Run: func(ctx context.Context) error {
			if err := CallSeeder(ctx, "admins"); err != nil {
				return err
			}
			return insertUser("Abigail")(ctx)
		}},
		{Name: "guests", Run: func(ctx context.Context) error {
			if err := CallSeeder(ctx, "members"); err != nil {
				return err
			}
			return CallSeeder(ctx, "visitors")
		}},
	}
	app := seedingApp(t, t.TempDir(), config.Local, seeders)
	if _, _, err := runCommand(t, app, "migrate"); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := runCommand(t, app, "db:seed", "members")
	// members calls admins, which finishes first.
	if want := "admins  <time>\nmembers  <time>\nDatabase seeded.\n"; err != nil || seeded(stderr) != want {
		t.Errorf("db:seed members printed %q with error %v, want %q", stderr, err, want)
	}
	if names := userNames(t, app.Context(t.Context())); strings.Join(names, ",") != "Taylor,Abigail" {
		t.Errorf("db:seed members wrote the users %v, want Taylor then Abigail", names)
	}

	ctx := app.Context(t.Context())
	if _, err := db.Table("users").Delete(ctx); err != nil {
		t.Fatal(err)
	}
	err = app.Seed(ctx, "admins", "members", "guests")
	if want := "seeding `guests`: seeder `visitors` isn't defined; the seeders are `admins`, `members`, `guests`"; err == nil || err.Error() != want {
		t.Errorf("Seed returned %v, want %q", err, want)
	}
	if names := userNames(t, ctx); strings.Join(names, ",") != "Taylor,Abigail" {
		t.Errorf("the run wrote the users %v, want each seeder's user once", names)
	}

	defer func() {
		if message, _ := recover().(string); !strings.HasPrefix(message, "laravel.CallSeeder needs a seeding run's context") {
			t.Errorf("CallSeeder outside a run panicked with %q", message)
		}
	}()
	_ = CallSeeder(ctx, "admins")
}

func TestSeederWithoutEventsMutesEvents(t *testing.T) {
	var fired int
	type seededEvent struct{}
	app, err := New(Options{
		Config: config.Default(),
		Listeners: []Listener{
			Listen(func(context.Context, seededEvent) error {
				fired++
				return nil
			}),
		},
		Seeders: []Seeder{
			{
				Name:          "quiet",
				WithoutEvents: true,
				Run: func(ctx context.Context) error {
					return event.Dispatch(ctx, seededEvent{})
				},
			},
			{
				Name: "loud",
				Run: func(ctx context.Context) error {
					return event.Dispatch(ctx, seededEvent{})
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("New returned %v", err)
	}
	defer app.Close()

	if err := app.Seed(app.Context(t.Context()), "quiet"); err != nil {
		t.Fatalf("Seed(quiet) returned %v", err)
	}
	if fired != 0 {
		t.Errorf("WithoutEvents seeder fired %d events, want 0", fired)
	}
	if err := app.Seed(app.Context(t.Context()), "loud"); err != nil {
		t.Fatalf("Seed(loud) returned %v", err)
	}
	if fired != 1 {
		t.Errorf("normal seeder fired %d events, want 1", fired)
	}
}
