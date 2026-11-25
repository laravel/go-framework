package view

import (
	"context"
	"errors"
	"html/template"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/reload"
	"go.laravel.com/internal/scope"
	"go.laravel.com/urls"
	"go.laravel.com/vite"
)

// VendorAsset returns the URL of a file that a package serves, such as its
// stylesheet, with a hash of the file so browsers fetch it again only when
// it changes, as a view's vendorAsset does:
//
//	link := view.VendorAsset(r, "inspire", "inspire.css")
//
// URLs are rooted at the request's host in a request and at APP_URL
// elsewhere. A file that doesn't exist gets a URL without a hash.
func VendorAsset(ctx context.Context, namespace, name string) string {
	name = strings.TrimPrefix(name, "/")
	link := urls.To(ctx, "vendor/"+namespace+"/"+name)
	assets := scope.Get[interface {
		AssetHash(namespace, name string) (string, bool)
	}](ctx, "view.VendorAsset")
	if id, ok := assets.AssetHash(namespace, name); ok {
		link += "?id=" + id
	}

	return link
}

// viteTags renders the tags that load Vite entry points. Without a build, it
// renders a comment and logs a warning, so pages still render, as in tests.
// While the development server runs in debug mode, the page also reloads
// when the application restarts or a view changes.
func viteTags(ctx context.Context, entries []string) (template.HTML, error) {
	assets := vite.From(ctx)
	tags, err := assets.Tags(ctx, entries...)
	if errors.Is(err, vite.ErrNoManifest) {
		scope.Logger(ctx).WarnContext(ctx, "Vite has no build, so pages load no assets: run npm run build, or npm run dev", "error", err)
		tags = "<!-- Vite manifest not found -->"
	} else if err != nil {
		return "", err
	}

	if _, hot := assets.HotURL(); hot && config.From(ctx).App.Debug {
		tags += template.HTML(reload.Script(config.From(ctx).App.BasePath, vite.CSPNonce(ctx)))
	}

	return tags, nil
}

// viteAsset returns the URL of a file that the Vite build processed. Without
// a build, it returns an empty URL and logs a warning.
func viteAsset(ctx context.Context, path string) (string, error) {
	url, err := vite.From(ctx).Asset(path)
	if errors.Is(err, vite.ErrNoManifest) {
		scope.Logger(ctx).WarnContext(ctx, "Vite has no build, so the asset has no URL: run npm run build, or npm run dev", "asset", path, "error", err)

		return "", nil
	}

	return url, err
}
