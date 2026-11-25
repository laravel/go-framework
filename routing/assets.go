package routing

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.laravel.com/web"
)

// vendorPrefix is the path that packages' assets are served under.
const vendorPrefix = "/vendor/"

// assets are packages' files, by namespace.
type assets struct {
	namespaces map[string]fs.FS
	// hashes are the hashes of the packages' files, which never change
	// while the application runs, by namespace/name.
	hashes sync.Map
	// overrides are the hashes of the application's own copies in
	// public/vendor, by path, with the size and time they were hashed at.
	overrides sync.Map
}

type ownAsset struct {
	size     int64
	modified time.Time
	hash     string
}

// Assets serves files, such as a package's stylesheets and scripts, at
// /vendor/<namespace>/ to GET and HEAD requests that match no route and no
// static file. A file of the same name in the static directory's
// vendor/<namespace> answers in its place, so an application may replace a
// package's file with its own.
//
// A request whose id query parameter is the file's hash, as the URL from
// [Router.AssetHash] has, may be cached for a year. Others must be checked
// with the server each time.
func (rt *Router) Assets(namespace string, files fs.FS) {
	if rt.table.assets.namespaces == nil {
		rt.table.assets.namespaces = map[string]fs.FS{}
	}
	rt.table.assets.namespaces[namespace] = files
}

// AssetHash returns a hash of the file that /vendor/<namespace>/<name>
// serves, which changes when the file does, and reports whether there is
// one.
func (rt *Router) AssetHash(namespace, name string) (string, bool) {
	return rt.table.assets.hash(rt.table.static, namespace, strings.TrimPrefix(name, "/"))
}

func (a *assets) hash(static, namespace, name string) (string, bool) {
	if own, ok := a.override(static, namespace, name); ok {
		return own, true
	}

	key := namespace + "/" + name
	if hash, ok := a.hashes.Load(key); ok {
		return hash.(string), true
	}
	contents, ok := a.read(namespace, name)
	if !ok {
		return "", false
	}
	hash := hashOf(contents)
	a.hashes.Store(key, hash)

	return hash, true
}

// override returns the hash of the application's own copy of a package's
// file, which it hashes again when the file changes.
func (a *assets) override(static, namespace, name string) (string, bool) {
	if static == "" || !fs.ValidPath(name) || !fs.ValidPath(namespace) {
		return "", false
	}

	path := filepath.Join(static, "vendor", namespace, filepath.FromSlash(name))
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if cached, ok := a.overrides.Load(path); ok {
		if own := cached.(ownAsset); own.size == info.Size() && own.modified.Equal(info.ModTime()) {
			return own.hash, true
		}
	}

	contents, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	hash := hashOf(contents)
	a.overrides.Store(path, ownAsset{size: info.Size(), modified: info.ModTime(), hash: hash})

	return hash, true
}

// read returns the contents of a package's file, and reports whether the
// namespace has a file of that name.
func (a *assets) read(namespace, name string) ([]byte, bool) {
	files := a.namespaces[namespace]
	if files == nil || !fs.ValidPath(name) || name == "." {
		return nil, false
	}

	info, err := fs.Stat(files, name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	contents, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, false
	}

	return contents, true
}

// serve returns the package's file that the request names, or nil when
// there is none.
func (a *assets) serve(r *web.Request) *web.Response {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return nil
	}
	rest, ok := strings.CutPrefix(r.URL.Path, vendorPrefix)
	if !ok {
		return nil
	}
	namespace, name, _ := strings.Cut(rest, "/")
	contents, ok := a.read(namespace, name)
	if !ok {
		return nil
	}

	// Without a static directory, the hash is the package's file's.
	hash, _ := a.hash("", namespace, name)
	cacheControl := "no-cache"
	if r.URL.Query().Get("id") == hash {
		cacheControl = "public, max-age=31536000, immutable"
	}

	return web.WrapHandler(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		w.Header().Set("ETag", `"`+hash+`"`)
		w.Header().Set("Cache-Control", cacheControl)
		http.ServeContent(w, hr, name, time.Time{}, bytes.NewReader(contents))
	}))(r)
}

func hashOf(contents []byte) string {
	hash := fnv.New64a()
	hash.Write(contents)

	return fmt.Sprintf("%016x", hash.Sum64())
}
