// Package vite writes the <script> and <link> tags that load a Vite build,
// or Vite's development server while it runs:
//
//	assets := vite.New("public")
//	tags, err := assets.Tags(ctx, "resources/css/app.css", "resources/js/app.ts")
//
// The tags for a build come from its manifest: public/build/manifest.json,
// where laravel-vite-plugin writes it, or Vite's own
// public/build/.vite/manifest.json. While the development server runs,
// laravel-vite-plugin writes the server's URL to public/hot, and the tags
// load the entry points from the server.
//
// The package doesn't build assets or start the development server.
// Applications reach it through the vite helper in their views, so few
// import it, other than to give a request a [Content Security Policy]
// nonce with [WithCSPNonce]. Code that holds a context reaches the
// application's Vite with [From].
//
// [Content Security Policy]: https://developer.mozilla.org/en-US/docs/Web/HTTP/Guides/CSP
package vite

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"html/template"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// ErrNoManifest means the build's manifest can't be read.
var ErrNoManifest = errors.New("vite: the manifest can't be read: run `npm run build`, or `npm run dev` for the development server")

// Vite finds the tags for a public directory's build. Use it through a
// pointer: it remembers the manifest it last read.
type Vite struct {
	// PublicDir is the directory the application serves its files from.
	PublicDir string
	// BuildDir is the build's directory inside PublicDir, as Vite's
	// build.outDir names it. Empty means PublicDir itself.
	BuildDir string
	// HotFile is the file the development server writes its URL to.
	HotFile string
	// Cache keeps the first answers of the hot file and the manifest, for
	// production, where neither changes while the application runs. Without
	// it, the hot file is read on every call and the manifest whenever its
	// modification time changes.
	Cache bool

	mu     sync.Mutex
	hot    *hot
	loaded *manifest
}

// From returns the Vite of the application that ctx carries, which reads
// the application's public directory. It panics when ctx doesn't carry the
// application.
func From(ctx context.Context) *Vite {
	return scope.Get[interface{ Vite() *Vite }](ctx, "vite.From").Vite()
}

// New returns a Vite for the public directory, with the build in its build
// directory and the hot file at its root, where laravel-vite-plugin writes
// them.
func New(publicDir string) *Vite {
	return &Vite{PublicDir: publicDir, BuildDir: "build", HotFile: filepath.Join(publicDir, "hot")}
}

type hot struct {
	url string
	ok  bool
}

type chunk struct {
	File    string   `json:"file"`
	CSS     []string `json:"css"`
	Imports []string `json:"imports"`
	// Integrity is the file's Subresource Integrity hash, which plugins
	// such as vite-plugin-manifest-sri add.
	Integrity string `json:"integrity"`
}

type manifest struct {
	path     string
	modified time.Time
	chunks   map[string]chunk
	// integrity holds each built file's integrity hash, since a chunk names
	// its stylesheets by their files rather than their chunks.
	integrity map[string]string
	hash      string
}

type nonceKey struct{}

// WithCSPNonce returns a copy of ctx in which the tags that load Vite's
// assets, and React Fast Refresh's script, carry nonce as their nonce
// attribute. A middleware gives each request a fresh nonce, and allows it
// in the response's Content-Security-Policy header:
//
//	nonce := rand.Text()
//	res := next(r.WithContext(vite.WithCSPNonce(r.Context(), nonce)))
//
//	return res.WithHeader("Content-Security-Policy", "script-src 'nonce-"+nonce+"'")
func WithCSPNonce(ctx context.Context, nonce string) context.Context {
	return context.WithValue(ctx, nonceKey{}, nonce)
}

// CSPNonce returns the nonce that [WithCSPNonce] gave ctx, or "" when it
// gave none. Views read it with cspNonce, for a script of their own.
func CSPNonce(ctx context.Context) string {
	nonce, _ := ctx.Value(nonceKey{}).(string)

	return nonce
}

// manifestPath returns the path of the build's manifest:
// .vite/manifest.json in the build directory, or manifest.json there when
// only that one exists.
func (v *Vite) manifestPath() string {
	build := filepath.Join(v.PublicDir, strings.Trim(v.BuildDir, "/"))
	current, plugin := filepath.Join(build, ".vite", "manifest.json"), filepath.Join(build, "manifest.json")
	if !exists(current) && exists(plugin) {
		return plugin
	}

	return current
}

// HotURL returns the development server's URL, and reports whether the
// server is running.
func (v *Vite) HotURL() (string, bool) {
	if !v.Cache {
		return readHot(v.HotFile)
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.hot == nil {
		url, ok := readHot(v.HotFile)
		v.hot = &hot{url, ok}
	}

	return v.hot.url, v.hot.ok
}

// Tags returns the tags that load the entry points, such as
// resources/js/app.tsx, with their stylesheets and the modules they import.
// While the development server runs, the tags load them from the server.
// Each tag carries the nonce that [WithCSPNonce] gave ctx, and the
// integrity hash that the build's manifest has for its file.
//
// Tags returns an error wrapping [ErrNoManifest] when there is no build, and
// an error when an entry point isn't in the build.
func (v *Vite) Tags(ctx context.Context, entries ...string) (template.HTML, error) {
	nonce := CSPNonce(ctx)
	if url, ok := v.HotURL(); ok {
		tags := []string{script(url+"/@vite/client", "", nonce)}
		for _, entry := range entries {
			if isCSS(entry) {
				tags = append(tags, stylesheet(url+"/"+entry, "", nonce))
			} else {
				tags = append(tags, script(url+"/"+entry, "", nonce))
			}
		}

		return template.HTML(strings.Join(tags, "\n")), nil
	}

	m, err := v.load()
	if err != nil {
		return "", err
	}

	var stylesheets, preloads, scripts []string
	for _, entry := range entries {
		c, ok := m.chunks[entry]
		if !ok {
			return "", fmt.Errorf("vite: %s isn't in the manifest %s: add it to the plugin's input and build again", entry, m.path)
		}

		collect(m.chunks, entry, map[string]bool{}, &stylesheets, &preloads)
		if isCSS(c.File) {
			stylesheets = appendUnique(stylesheets, c.File)
		} else {
			scripts = appendUnique(scripts, c.File)
		}
	}

	var tags []string
	for _, file := range stylesheets {
		tags = append(tags, stylesheet(v.asset(file), m.integrity[file], nonce))
	}
	for _, file := range preloads {
		if !slices.Contains(scripts, file) {
			tags = append(tags, `<link rel="modulepreload" href="`+html.EscapeString(v.asset(file))+`"`+attributes(m.integrity[file], nonce)+`>`)
		}
	}
	for _, file := range scripts {
		tags = append(tags, script(v.asset(file), m.integrity[file], nonce))
	}

	return template.HTML(strings.Join(tags, "\n")), nil
}

// collect gathers the files of the stylesheets and modules that key
// imports. Imported stylesheets come first at every depth, so a chunk's own
// styles win the cascade.
func collect(chunks map[string]chunk, key string, visited map[string]bool, stylesheets, preloads *[]string) {
	if visited[key] {
		return
	}
	visited[key] = true

	c, ok := chunks[key]
	if !ok {
		return
	}
	for _, imported := range c.Imports {
		if dependency, ok := chunks[imported]; ok {
			*preloads = appendUnique(*preloads, dependency.File)
		}
		collect(chunks, imported, visited, stylesheets, preloads)
	}
	for _, css := range c.CSS {
		*stylesheets = appendUnique(*stylesheets, css)
	}
}

// ReactRefresh returns the script that sets up React Fast Refresh while the
// development server runs, and nothing otherwise. Put it before the tags.
// The script carries the nonce that [WithCSPNonce] gave ctx.
func (v *Vite) ReactRefresh(ctx context.Context) template.HTML {
	url, ok := v.HotURL()
	if !ok {
		return ""
	}

	return template.HTML(`<script type="module"` + attributes("", CSPNonce(ctx)) + `>
import RefreshRuntime from '` + html.EscapeString(url) + `/@react-refresh'
RefreshRuntime.injectIntoGlobalHook(window)
window.$RefreshReg$ = () => {}
window.$RefreshSig$ = () => (type) => type
window.__vite_plugin_react_preamble_installed__ = true
</script>`)
}

// Asset returns the URL of a file that the build processed, such as an
// image in resources/images that the plugin's assets option lists. The
// file keeps its path in the source, as in resources/images/logo.png, and
// the URL names the build's copy, with a hash of its contents. While the
// development server runs, the URL is the server's.
//
// Asset returns an error wrapping [ErrNoManifest] when there is no build,
// and an error when the file isn't in the build.
func (v *Vite) Asset(path string) (string, error) {
	path = strings.TrimPrefix(path, "/")
	if url, ok := v.HotURL(); ok {
		return url + "/" + path, nil
	}

	m, err := v.load()
	if err != nil {
		return "", err
	}
	c, ok := m.chunks[path]
	if !ok {
		return "", fmt.Errorf("vite: %s isn't in the manifest %s: add it to the plugin's assets and build again", path, m.path)
	}

	return v.asset(c.File), nil
}

// ManifestHash returns a hash of the build's manifest, which changes with
// every build that changes an asset. It suits Inertia's asset version.
func (v *Vite) ManifestHash() (string, error) {
	m, err := v.load()
	if err != nil {
		return "", err
	}

	return m.hash, nil
}

func (v *Vite) load() (*manifest, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.Cache && v.loaded != nil {
		return v.loaded, nil
	}

	path := v.manifestPath()
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoManifest, err)
	}
	if v.loaded != nil && v.loaded.path == path && v.loaded.modified.Equal(info.ModTime()) {
		return v.loaded, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoManifest, err)
	}
	var chunks map[string]chunk
	if err := json.Unmarshal(raw, &chunks); err != nil {
		return nil, fmt.Errorf("vite: %s isn't a Vite manifest: %w", path, err)
	}

	integrity := map[string]string{}
	for _, c := range chunks {
		if c.Integrity != "" {
			integrity[c.File] = c.Integrity
		}
	}

	hash := fnv.New64a()
	hash.Write(raw)
	v.loaded = &manifest{path: path, modified: info.ModTime(), chunks: chunks, integrity: integrity, hash: fmt.Sprintf("%016x", hash.Sum64())}

	return v.loaded, nil
}

func (v *Vite) asset(file string) string {
	// An empty build directory must not make //file, which browsers read
	// as a URL on another host.
	if build := strings.Trim(v.BuildDir, "/"); build != "" {
		return "/" + build + "/" + file
	}

	return "/" + file
}

func readHot(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}

	return strings.TrimRight(strings.TrimSpace(string(raw)), "/"), true
}

func exists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

func isCSS(path string) bool {
	return slices.ContainsFunc([]string{".css", ".scss", ".sass", ".less", ".styl", ".pcss"}, func(extension string) bool {
		return strings.HasSuffix(path, extension)
	})
}

func appendUnique(items []string, item string) []string {
	if slices.Contains(items, item) {
		return items
	}

	return append(items, item)
}

func script(src, integrity, nonce string) string {
	return `<script type="module" src="` + html.EscapeString(src) + `"` + attributes(integrity, nonce) + `></script>`
}

func stylesheet(href, integrity, nonce string) string {
	return `<link rel="stylesheet" href="` + html.EscapeString(href) + `"` + attributes(integrity, nonce) + `>`
}

// attributes renders a tag's integrity and nonce attributes, leaving out
// the empty ones.
func attributes(integrity, nonce string) string {
	var attrs string
	if integrity != "" {
		attrs += ` integrity="` + html.EscapeString(integrity) + `"`
	}
	if nonce != "" {
		attrs += ` nonce="` + html.EscapeString(nonce) + `"`
	}

	return attrs
}
