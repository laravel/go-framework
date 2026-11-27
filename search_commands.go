package laravel

import (
	"context"
	"flag"

	"go.laravel.com/console"
)

type searchImportCommand struct {
	app   *App
	fresh bool
}

func (*searchImportCommand) Name() string { return "search:import" }
func (*searchImportCommand) Description() string {
	return "Send a searchable model's rows to its search index"
}

func (*searchImportCommand) Arguments() []Argument {
	return []Argument{{Name: "MODEL", Description: "The searchable model to import, such as Post or models.Post", Required: true}}
}

func (cmd *searchImportCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&cmd.fresh, "fresh", false, "Remove every document from the index before importing")
}

func (cmd *searchImportCommand) Run(ctx context.Context, c *console.Console) error {
	imported, err := cmd.app.searcher.Import(ctx, c.Args[0], cmd.fresh)
	if err != nil {
		return err
	}

	switch {
	case imported.Skipped:
		c.Infof("The `database` engine searches `%s`'s table, so there's nothing to import.", imported.Model)
	case imported.Queued:
		c.Successf("%d `%s` rows queued for index `%s`.", imported.Rows, imported.Model, imported.Index)
	default:
		c.Successf("%d `%s` rows imported into index `%s`.", imported.Rows, imported.Model, imported.Index)
	}

	return nil
}

type searchFlushCommand struct{ app *App }

func (*searchFlushCommand) Name() string { return "search:flush" }
func (*searchFlushCommand) Description() string {
	return "Remove every document from a searchable model's index"
}

func (*searchFlushCommand) Arguments() []Argument {
	return []Argument{{Name: "MODEL", Description: "The searchable model whose index to flush, such as Post or models.Post", Required: true}}
}

func (cmd *searchFlushCommand) Run(ctx context.Context, c *console.Console) error {
	flushed, err := cmd.app.searcher.Flush(ctx, c.Args[0])
	if err != nil {
		return err
	}
	if flushed.Skipped {
		c.Infof("The `database` engine searches `%s`'s table, so there's nothing to flush.", flushed.Model)
		return nil
	}
	c.Successf("Index `%s` flushed.", flushed.Index)

	return nil
}
