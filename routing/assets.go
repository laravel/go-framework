package routing

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.laravel.com/internal/mediatype"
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

// Assets mounts files (such as a package's stylesheets and scripts) at
// /vendor/<namespace>/ for unmatched GET and HEAD requests that do not match a
// static file. Placing a file with the same relative path under the static
// directory's vendor/<namespace> overrides the mounted asset.
//
// Requests whose "id" query parameter matches the hash from [Router.AssetHash]
// receive a one-year immutable Cache-Control header. Other requests receive
// Cache-Control: no-cache and an ETag header.
func (rt *Router) Assets(namespace string, files fs.FS) {
	if rt.table.assets.namespaces == nil {
		rt.table.assets.namespaces = map[string]fs.FS{}
	}
	rt.table.assets.namespaces[namespace] = files
}

// AssetHash returns a content hash for the asset served at
// /vendor/<namespace>/<name> and reports whether that asset exists. If the
// application overrides the asset in its static directory, AssetHash hashes
// the override.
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
	if files == nil || !fs.ValidPath(name) {
		return nil, false
	}

	// Reading a directory fails, so only files are served.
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
		if contentType := mediatype.ByExtension(path.Ext(name)); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		http.ServeContent(w, hr, name, time.Time{}, bytes.NewReader(contents))
	}))(r)
}

func hashOf(contents []byte) string {
	hash := fnv.New64a()
	hash.Write(contents)

	return fmt.Sprintf("%016x", hash.Sum64())
}
