package laravel

import (
	"context"
	"flag"

	"go.laravel.com/console"
	"go.laravel.com/search"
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
	flags.BoolVar(&cmd.fresh, "fresh", false, "Remove every document from the index before importing, and embed every row again")
}

func (cmd *searchImportCommand) Run(ctx context.Context, c *console.Console) error {
	imported, err := cmd.app.searcher.Import(ctx, c.Args[0], cmd.fresh)
	if err != nil {
		return err
	}

	switch {
	case imported.Skipped && imported.Engine == "database":
		c.Infof("The `database` engine searches `%s`'s table, so there's nothing to import.", imported.Model)
	case imported.Skipped:
		c.Infof("The `%s` engine keeps no index, so there's nothing to import.", imported.Engine)
	case imported.Embedded && cmd.fresh && imported.Queued:
		c.Successf("%d `%s` %s queued for embedding again.", imported.Rows, imported.Model, rows(imported.Rows))
	case imported.Embedded && cmd.fresh:
		c.Successf("%d `%s` %s embedded again.", imported.Rows, imported.Model, rows(imported.Rows))
	case imported.Embedded && imported.Queued:
		c.Successf("%d `%s` %s without an embedding queued for embedding.", imported.Rows, imported.Model, rows(imported.Rows))
	case imported.Embedded:
		c.Successf("%d `%s` %s without an embedding embedded.", imported.Rows, imported.Model, rows(imported.Rows))
	case imported.Queued:
		c.Successf("%d `%s` %s queued for index `%s`.", imported.Rows, imported.Model, rows(imported.Rows), imported.Index)
	default:
		c.Successf("%d `%s` %s imported into index `%s`.", imported.Rows, imported.Model, rows(imported.Rows), imported.Index)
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
		c.Infof("The `%s` engine keeps no indexes, so there's no index `%s` to flush.", flushed.Engine, flushed.Index)
		return nil
	}
	if !flushed.Existed {
		c.Infof("Index `%s` doesn't exist, so there's nothing to flush.", flushed.Index)
		return nil
	}
	c.Successf("Index `%s` flushed.", flushed.Index)

	return nil
}

func rows(n int) string {
	if n == 1 {
		return "row"
	}

	return "rows"
}

type searchIndexCommand struct{ app *App }

func (*searchIndexCommand) Name() string { return "search:index" }
func (*searchIndexCommand) Description() string {
	return "Create each searchable model's index and update its settings"
}

func (*searchIndexCommand) Arguments() []Argument {
	return []Argument{{Name: "MODEL", Description: "The searchable models whose indexes to sync, such as Post, or every searchable model's", Many: true}}
}

func (cmd *searchIndexCommand) Run(ctx context.Context, c *console.Console) error {
	synced, err := cmd.app.searcher.SyncIndexes(ctx, c.Args...)
	for _, result := range synced {
		if result.Skipped {
			c.Infof("The `%s` engine keeps no indexes, so there's no index to create.", result.Engine)
			return err
		}
		switch result.Synced {
		case search.IndexCreated:
			c.Successf("Index `%s` created.", result.Index)
		case search.IndexUpdated:
			c.Successf("Index `%s` updated.", result.Index)
		default:
			c.Successf("Index `%s` is up to date.", result.Index)
		}
	}
	if err == nil && len(synced) == 0 {
		c.Infof("No model is listed in laravel.Options.Searchable, so there's no index to create.")
	}

	return err
}

type searchDeleteIndexCommand struct{ app *App }

func (*searchDeleteIndexCommand) Name() string { return "search:delete-index" }
func (*searchDeleteIndexCommand) Description() string {
	return "Delete a search index and its documents"
}

func (*searchDeleteIndexCommand) Arguments() []Argument {
	return []Argument{{Name: "NAME", Description: "The searchable model whose index to delete, such as Post, or the index's name, such as posts, which SEARCH_PREFIX goes in front of", Required: true}}
}

func (cmd *searchDeleteIndexCommand) Run(ctx context.Context, c *console.Console) error {
	name, existed, indexless, err := cmd.app.searcher.DeleteIndex(ctx, c.Args[0])
	switch {
	case err != nil:
		return err
	case indexless != "":
		c.Infof("The `%s` engine keeps no indexes, so there's no index `%s` to delete.", indexless, name)
	case !existed:
		c.Infof("Index `%s` doesn't exist, so there's nothing to delete.", name)
	default:
		c.Successf("Index `%s` deleted.", name)
	}

	return nil
}
