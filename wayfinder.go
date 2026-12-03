package laravel

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/internal/wayfinder"
	"go.laravel.com/internal/wayfinder/source"
	"go.laravel.com/str"
)

// wayfinderGenerateCommand writes typed TypeScript functions for the
// application's routes, as Laravel Wayfinder does for PHP applications.
type wayfinderGenerateCommand struct {
	app *App

	path, basePath, appPath string
	fresh, check            bool
	// The Wayfinder Vite plugin's flags, which config.Wayfinder replaces.
	skipActions, skipRoutes, withForm, skipDatabase bool
}

func (*wayfinderGenerateCommand) Name() string { return "wayfinder:generate" }

func (*wayfinderGenerateCommand) Description() string {
	return "Generate TypeScript definitions for your routes and handlers"
}

func (w *wayfinderGenerateCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&w.path, "path", "", "The `directory` to write into, resources/js/wayfinder by default")
	flags.StringVar(&w.basePath, "base-path", "", "The `directory` of the Go module to read, the application's root by default")
	flags.StringVar(&w.appPath, "app-path", "", "Comma-separated `directories` whose packages to read for types, the whole module by default")
	flags.BoolVar(&w.fresh, "fresh", false, "Accepted for parity with PHP Wayfinder; every run reads the source afresh")
	flags.BoolVar(&w.check, "check", false, "Write nothing, and fail if any file is out of date")
	flags.BoolVar(&w.skipActions, "skip-actions", false, "Skip the handlers' files, as WAYFINDER_GENERATE_ROUTE_ACTIONS=false does, for the Wayfinder Vite plugin")
	flags.BoolVar(&w.skipRoutes, "skip-routes", false, "Skip the named routes' files, as WAYFINDER_GENERATE_NAMED_ROUTES=false does, for the Wayfinder Vite plugin")
	flags.BoolVar(&w.withForm, "with-form", false, "Accepted for the Wayfinder Vite plugin; WAYFINDER_GENERATE_FORM_VARIANT decides the form variants")
	flags.BoolVar(&w.skipDatabase, "skip-database", false, "Accepted for the Wayfinder Vite plugin; types never come from the database")
}

func (w *wayfinderGenerateCommand) Run(_ context.Context, c *console.Console) error {
	base := w.path
	if base == "" {
		base = filepath.Join("resources", "js", "wayfinder")
	}
	if !filepath.IsAbs(base) {
		base = filepath.Join(w.app.Config().App.BasePath, base)
	}

	var appPaths []string
	for p := range strings.SplitSeq(w.appPath, ",") {
		if p = strings.TrimSpace(p); p != "" {
			appPaths = append(appPaths, p)
		}
	}
	options := wayfinder.Options{Base: base, Check: w.check, SkipActions: w.skipActions, SkipRoutes: w.skipRoutes}
	changes, err := w.app.generateWayfinder(options, w.basePath, appPaths)
	if err != nil {
		return err
	}
	count := len(changes.Written) + len(changes.Removed)
	if count == 0 {
		c.Successf("The TypeScript in `%s` is up to date.", base)

		return nil
	}
	if !w.check {
		c.Successf("Updated %d TypeScript %s in `%s`.", count, str.Plural("file", count), base)

		return nil
	}
	lines := []string{"The TypeScript in `" + base + "` is out of date, so run `wayfinder:generate`:"}
	for _, p := range changes.Written {
		lines = append(lines, "  `"+p+"` is out of date")
	}
	for _, p := range changes.Removed {
		lines = append(lines, "  `"+p+"` is no longer generated")
	}
	c.Error(strings.Join(lines, "\n"))

	return console.Exit(1)
}

// generateWayfinder reads the application's routes and the source of the
// module at basePath, the application's root when empty, and generates
// their TypeScript with options and [config.Wayfinder]. appPaths limits
// the packages read for types. It reads the source, not the database, so
// it needs no service the application connects to.
func (a *App) generateWayfinder(options wayfinder.Options, basePath string, appPaths []string) (wayfinder.Changes, error) {
	cfg := a.Config()
	wf := cfg.Wayfinder
	if basePath == "" {
		basePath = cfg.App.BasePath
	} else {
		if !filepath.IsAbs(basePath) {
			basePath = filepath.Join(cfg.App.BasePath, basePath)
		}
		if _, err := os.Stat(filepath.Join(basePath, "go.mod")); err != nil {
			return wayfinder.Changes{}, fmt.Errorf("the base path `%s` isn't a Go module: it has no go.mod", basePath)
		}
	}
	module := source.Open(basePath)
	types, err := module.Types(source.TypeOptions{
		SkipModels: !wf.Models, SkipEnums: !wf.Enums,
		SkipShared: !wf.InertiaSharedData, SkipChannels: !wf.BroadcastChannels, SkipEvents: !wf.BroadcastEvents,
		AppPaths: appPaths,
	})
	if err != nil {
		return wayfinder.Changes{}, err
	}
	options.Types = types
	options.SkipActions = options.SkipActions || !wf.Actions
	options.SkipRoutes = options.SkipRoutes || !wf.Named
	options.SkipForms, options.SkipEnums = !wf.FormVariant, !wf.Enums
	options.InertiaComponent = wf.InertiaComponent
	if wf.EnvironmentVariables {
		options.Env = wayfinder.ReadEnv(basePath)
	}
	options.Echo = wayfinder.UsesEcho(basePath)

	routes := wayfinder.Ignore(a.Routes(), wf.IgnoreNames, wf.IgnoreURLs)

	return wayfinder.Generate(wayfinder.Convert(routes, cfg.App.URL, module), options)
}

// refreshWayfinder regenerates resources/js/wayfinder when serve starts in
// the local environment of an application with a frontend, so the
// TypeScript follows the routes. It warns rather than stop serve.
func (a *App) refreshWayfinder(c *console.Console) {
	cfg := a.Config()
	if cfg.App.Env != config.Local {
		return
	}
	frontend := filepath.Join(cfg.App.BasePath, "resources", "js")
	if info, err := os.Stat(frontend); err != nil || !info.IsDir() {
		return
	}
	base := filepath.Join(frontend, "wayfinder")
	changes, err := a.generateWayfinder(wayfinder.Options{Base: base}, "", nil)
	switch {
	case err != nil:
		c.Warnf("Wayfinder couldn't update `%s`: %v", base, err)
	case len(changes.Written)+len(changes.Removed) > 0:
		count := len(changes.Written) + len(changes.Removed)
		c.Infof("Updated %d TypeScript %s in `%s`.", count, str.Plural("file", count), base)
	}
}
