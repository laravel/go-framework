package laravel

import (
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"go.laravel.com/config"
	"go.laravel.com/internal/translations"
	"go.laravel.com/internal/views"
	"go.laravel.com/internal/viewset"
	"go.laravel.com/view"
)

func viewNamespaces(packages map[string]fs.FS) map[string]fs.FS {
	namespaces := views.Namespaces()
	maps.Copy(namespaces, packages)

	return namespaces
}

// newViews parses the application's views with those of Laravel and its
// packages, with Laravel's functions, then the packages', then the
// application's. In debug mode, the application's views are read from
// resources/views on disk when it's there, and read again when they change,
// so an edit shows without a restart.
func newViews(cfg *config.Config, namespaces map[string]fs.FS, packages []func(ctx context.Context) template.FuncMap, options Options) (*viewset.Set, error) {
	app, reload := options.Views, false
	if dir := filepath.Join(cfg.App.BasePath, "resources", "views"); cfg.App.Debug && app != nil {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			app, reload = os.DirFS(dir), true
		}
	}

	return viewset.New(viewset.Options{
		Namespaces: namespaces,
		App:        app,
		Reload:     reload,
		Helpers:    view.Funcs,
		Funcs:      otherViewFuncs(packages, options.ViewFuncs),
	})
}

// newTranslations reads the translations of the application and its packages.
// In debug mode, the application's are read from lang on disk when it has
// any, and read again when they change, as its views are.
func newTranslations(cfg *config.Config, logger *slog.Logger, packages []*translations.Files, options Options) (*translations.Set, error) {
	app, reload := options.Translations, false
	if dir := filepath.Join(cfg.App.BasePath, langDir); cfg.App.Debug && app != nil {
		if files, _ := fs.Glob(os.DirFS(dir), "*.json"); len(files) > 0 {
			app, reload = os.DirFS(dir), true
		}
	}
	set, err := translations.New(translations.Options{
		Locale:   cfg.App.Locale,
		Fallback: cfg.App.FallbackLocale,
		Packages: packages,
		App:      app,
		Reload:   reload,
		Logger:   logger,
	})
	if err != nil {
		return nil, fmt.Errorf("laravel: Options.Translations: %w", err)
	}

	return set, nil
}

func otherViewFuncs(packages []func(ctx context.Context) template.FuncMap, app func(ctx context.Context) template.FuncMap) func(ctx context.Context) template.FuncMap {
	if app != nil {
		packages = append(slices.Clip(packages), app)
	}
	if len(packages) == 0 {
		return nil
	}

	return func(ctx context.Context) template.FuncMap {
		funcs := template.FuncMap{}
		for _, own := range packages {
			maps.Copy(funcs, own(ctx))
		}

		return funcs
	}
}
