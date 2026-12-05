package laravel

import (
	"context"
	"flag"
	"os"
	"path/filepath"

	"go.laravel.com/console"
	"go.laravel.com/inertia"
)

type inertiaTypesCommand struct {
	app *App

	output string
}

func (*inertiaTypesCommand) Name() string { return "inertia:types" }
func (*inertiaTypesCommand) Description() string {
	return "Generate TypeScript types for typed Inertia pages"
}

func (cmd *inertiaTypesCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.output, "output", "resources/js/types/pages.d.ts", "Write the declaration file to this `path`")
}

func (cmd *inertiaTypesCommand) Run(_ context.Context, c *console.Console) error {
	pages := cmd.app.inertiaPages
	if dir := filepath.Dir(cmd.output); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(cmd.output, []byte(inertia.TypeScript(pages...)), 0o644); err != nil {
		return err
	}
	c.Infof("Wrote %d Inertia page types to `%s`.", len(pages), cmd.output)
	if len(pages) == 0 {
		c.Info("No Inertia pages are registered. Register them with `Options.InertiaPages`.")
	}

	return nil
}
