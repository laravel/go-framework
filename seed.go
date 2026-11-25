package laravel

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/factory"
	"go.laravel.com/internal/terminal"
)

// A Seeder fills a database with rows to work with, such as a user to log
// in as, or the roles an application expects. The db:seed command runs an
// application's seeders, which the skeleton lists in database/seeders:
//
//	var All = []laravel.Seeder{
//		{Name: "users", Run: users},
//	}
//
//	func users(ctx context.Context) error {
//		password, err := hash.Make(ctx, "password")
//		if err != nil {
//			return err
//		}
//
//		return db.Table("users").Insert(ctx, db.Values{"email": "taylor@laravel.com", "password": password})
//	}
type Seeder struct {
	// Name is the name that db:seed takes to run only this seeder.
	Name string
	// WithoutEvents mutes model and application events while this seeder
	// runs, as [event.Muted] does.
	WithoutEvents bool
	// Run writes the seeder's rows through ctx, which is in a transaction
	// that every seeder of the run shares, so when one fails, nothing the
	// run wrote is kept. Queries, models, and factories that run with ctx
	// join it, and its factories share one faker. Its ctx reaches the rest
	// of the application too, such as its hasher and storage.
	Run func(ctx context.Context) error
}

type dbSeedCommand struct {
	app *App

	force    bool
	database string
}

func (*dbSeedCommand) Name() string        { return "db:seed" }
func (*dbSeedCommand) Description() string { return "Seed the database with rows" }

func (*dbSeedCommand) Arguments() []Argument {
	return []Argument{{Name: "SEEDER", Description: "The seeder to run; omit it to run every seeder"}}
}

func (s *dbSeedCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&s.force, "force", false, "Run without asking in production")
	flags.StringVar(&s.database, "database", "", "Seed the connection with this `name`, instead of the default database")
}

// Run runs the seeder that the argument names, or every seeder.
func (s *dbSeedCommand) Run(ctx context.Context, c *console.Console) error {
	target, err := s.app.migrationTarget(s.database)
	if err != nil {
		return err
	}
	seeders := s.app.seeders
	if len(c.Args) > 0 {
		if seeders, err = s.app.seeder(c.Args[0]); err != nil {
			return err
		}
	}
	if err := s.app.confirmInProduction(ctx, c, s.force); err != nil {
		return err
	}

	return s.app.runSeeders(ctx, c, target.conn, seeders)
}

// Seed runs the seeders called names, in order, or every seeder when names
// is empty, as db:seed does, with ctx, so they write their rows in the
// transaction that ctx is in, if any. laraveltest's client.Seed seeds a
// test's transaction with it:
//
//	err := app.Seed(ctx, "roles", "products")
func (a *App) Seed(ctx context.Context, names ...string) error {
	seeders := a.seeders
	if len(names) > 0 {
		seeders = nil
		for _, name := range names {
			named, err := a.seeder(name)
			if err != nil {
				return err
			}
			seeders = append(seeders, named...)
		}
	}
	ctx, run := a.seeding(ctx, nil)
	for _, seeder := range seeders {
		if err := run.call(ctx, seeder); err != nil {
			return fmt.Errorf("seeding `%s`: %w", seeder.Name, err)
		}
	}

	return nil
}

// seeders returns the packages' seeders, then the application's, leaving
// out a package's seeder that one of the application's replaces.
func seeders(packages, own []Seeder) []Seeder {
	kept := slices.DeleteFunc(slices.Clone(packages), func(seeder Seeder) bool {
		return slices.ContainsFunc(own, func(mine Seeder) bool { return mine.Name == seeder.Name })
	})

	return slices.Concat(kept, own)
}

// seeder returns the seeder called name, alone in a list. A name that isn't
// a seeder's is an error, since it comes from the command line.
func (a *App) seeder(name string) ([]Seeder, error) {
	names := make([]string, len(a.seeders))
	for i, seeder := range a.seeders {
		if seeder.Name == name {
			return []Seeder{seeder}, nil
		}
		names[i] = seeder.Name
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the application has no seeder named `%s`; add it to Options.Seeders", name)
	}

	return nil, fmt.Errorf("the application has no seeder named `%s`; its seeders are `%s`", name, strings.Join(names, "`, `"))
}

// runSeeders runs the seeders in order, in one transaction, so that when
// one fails, nothing the run wrote is kept.
func (a *App) runSeeders(ctx context.Context, c *console.Console, conn *db.DB, seeders []Seeder) error {
	if len(seeders) == 0 {
		c.Info("No seeders found.")

		return nil
	}

	ctx, run := a.seeding(ctx, func(name string, took time.Duration) {
		c.Successf("%s  %s", name, terminal.Muted.Paint(terminal.Elapsed(took), terminal.Detect(c.Stdout())))
	})
	err := db.Transaction(conn.Context(ctx), func(ctx context.Context) error {
		for _, seeder := range seeders {
			if err := run.call(ctx, seeder); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return err
	}
	c.Success("Database seeded.")

	return nil
}

// CallSeeder runs the application's seeder called name from another
// seeder, with ctx, so its rows join the run's transaction:
//
//	func comments(ctx context.Context) error {
//		if err := laravel.CallSeeder(ctx, "posts"); err != nil {
//			return err
//		}
//
//		// Add comments to the posts...
//	}
//
// Each seeder runs at most once in a seeding run, whether db:seed runs it,
// another seeder calls it, or both, so a seeder may call the seeders it
// depends on and their rows are still written once. It fails when the
// application has no seeder called name, and panics when ctx isn't a
// seeding run's, such as a command's.
func CallSeeder(ctx context.Context, name string) error {
	run, ok := ctx.Value(seedRunKey{}).(*seedRun)
	if !ok {
		panic("laravel.CallSeeder needs a seeding run's context: call it from a seeder, with the ctx that its Run received")
	}
	seeder, err := run.app.seeder(name)
	if err != nil {
		return err
	}

	return run.call(ctx, seeder[0])
}

type seedRunKey struct{}

// A seedRun is one run of seeders, which runs each seeder at most once.
type seedRun struct {
	app *App
	// done reports a seeder that finished and how long it took, or is nil.
	done func(name string, took time.Duration)
	ran  map[string]bool
}

// call runs the seeder with ctx, unless it already ran in the run.
func (run *seedRun) call(ctx context.Context, seeder Seeder) error {
	if run.ran[seeder.Name] {
		return nil
	}
	run.ran[seeder.Name] = true
	start := time.Now()
	runCtx := ctx
	if seeder.WithoutEvents {
		runCtx = event.Muted(runCtx)
	}
	if err := seeder.Run(runCtx); err != nil {
		return err
	}
	if run.done != nil {
		run.done(seeder.Name, time.Since(start))
	}

	return nil
}

// seeding starts a seeding run in ctx, with a faker that the run's
// factories share, unless ctx has one, such as a test's.
func (a *App) seeding(ctx context.Context, done func(name string, took time.Duration)) (context.Context, *seedRun) {
	run := &seedRun{app: a, done: done, ran: map[string]bool{}}
	ctx = factory.WithFaker(ctx, factory.FakerOf(ctx))

	return context.WithValue(ctx, seedRunKey{}, run), run
}
