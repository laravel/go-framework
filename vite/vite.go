// Package vite renders the <script> and <link> tags that load assets from a
// Vite build or from Vite's development server while it is running:
//
//	assets := vite.New("public")
//	tags, err := assets.Tags(ctx, "resources/css/app.css", "resources/js/app.ts")
//
// Production tags come from the build manifest at public/build/.vite/manifest.json
// or public/build/manifest.json. While the development server runs, it writes its
// URL to public/hot, and [Vite.Tags] loads entry points directly from that server.
//
// This package does not compile assets or start the development server. Most
// applications call it through view helpers rather than importing it directly,
// except to attach a [Content Security Policy] nonce with [WithCSPNonce] or
// look up the application's [Vite] instance with [From].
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

// ErrNoManifest reports that the Vite build manifest could not be read.
var ErrNoManifest = errors.New("vite: the manifest can't be read: run `npm run build`, or `npm run dev` for the development server")

// Vite resolves asset URLs and HTML tags for a public directory's Vite build.
// Pass a pointer to Vite because it caches the last manifest it loaded.
type Vite struct {
	// PublicDir is the directory from which the application serves public files.
	PublicDir string
	// BuildDir is the build output directory inside PublicDir, matching Vite's
	// build.outDir option. Leave it empty when build files live directly in PublicDir.
	BuildDir string
	// HotFile is the path to the file where the Vite development server writes its URL.
	HotFile string
	// Cache retains the first hot-file lookup and manifest read for the lifetime
	// of the process. Enable it in production where neither file changes while the
	// application runs. When false, HotFile is read on every call and the manifest
	// is reloaded whenever its modification time changes.
	Cache bool

	mu     sync.Mutex
	hot    *hot
	loaded *manifest
	builds map[string]*Vite
}

// Build returns a [Vite] for the build output in dir inside PublicDir, for an
// application with more than one Vite build, such as a separate admin build.
// It shares v's public directory, hot file and caching, and keeps its own
// manifest, so calling Build again with the same dir reuses what it loaded.
func (v *Vite) Build(dir string) *Vite {
	dir = strings.Trim(dir, "/")
	if dir == strings.Trim(v.BuildDir, "/") {
		return v
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	build, ok := v.builds[dir]
	if !ok {
		build = &Vite{PublicDir: v.PublicDir, BuildDir: dir, HotFile: v.HotFile, Cache: v.Cache}
		if v.builds == nil {
			v.builds = make(map[string]*Vite)
		}
		v.builds[dir] = build
	}

	return build
}

// From returns the [Vite] instance attached to ctx, configured for the
// application's public directory. It panics if ctx does not carry an
// application scope.
func From(ctx context.Context) *Vite {
	return scope.Get[interface{ Vite() *Vite }](ctx, "vite.From").Vite()
}

// New returns a [Vite] configured for publicDir, expecting build output in
// publicDir/build and the development server's hot file at publicDir/hot.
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

// WithCSPNonce returns a copy of ctx carrying nonce so [Vite.Tags] and
// [Vite.ReactRefresh] include it as the nonce attribute on every generated
// tag. Middleware can generate a fresh nonce per request and allow it in the
// Content-Security-Policy response header:
//
//	nonce := rand.Text()
//	res := next(r.WithContext(vite.WithCSPNonce(r.Context(), nonce)))
//
//	return res.WithHeader("Content-Security-Policy", "script-src 'nonce-"+nonce+"'")
func WithCSPNonce(ctx context.Context, nonce string) context.Context {
	return context.WithValue(ctx, nonceKey{}, nonce)
}

// CSPNonce returns the nonce attached to ctx by [WithCSPNonce], or an empty
// string if none was set. Views can read this value through the cspNonce
// template function for inline scripts.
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

// HotURL returns the Vite development server's base URL and reports whether
// the server is currently running.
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

// Tags returns the HTML tags that load the given entry points, such as
// "resources/js/app.tsx", along with their stylesheets and imported module
// preloads. While the development server is running, Tags points to the server
// instead of the build manifest. Every tag includes any nonce attached to ctx
// with [WithCSPNonce] and any Subresource Integrity hash recorded in the
// manifest.
//
// Tags returns an error wrapping [ErrNoManifest] if the manifest cannot be
// read, or an error if the manifest is invalid JSON or omits a requested entry
// point.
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

// ReactRefresh returns the module script that enables React Fast Refresh while
// the development server is running, or an empty string in production. Place
// its output before [Vite.Tags]. The script carries any nonce attached to ctx
// with [WithCSPNonce].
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

// Asset returns the public URL for a Vite-processed asset such as
// "resources/images/logo.png". In production it resolves the hashed filename
// from the build manifest. While the development server is running it returns
// the server URL.
//
// Asset returns an error wrapping [ErrNoManifest] if the manifest cannot be
// read, or an error if the manifest is invalid JSON or does not contain path.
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

// ManifestHash returns a hex hash of the build manifest contents. The value
// changes whenever a build updates any asset, making it suitable as an Inertia
// asset version.
//
// ManifestHash returns an error wrapping [ErrNoManifest] if the manifest
// cannot be read, or an error if the manifest is invalid JSON.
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
