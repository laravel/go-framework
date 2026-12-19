package laravel

import (
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/routing"
	"go.laravel.com/storage"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// mountDisks serves each local disk that has a mount at its mount, after
// the routes, so a route at the same path wins. Each is a fallback named
// storage.<disk>, such as storage.public.
func mountDisks(router *routing.Router, cfg config.Filesystems) {
	var mounts mountedDisks
	for _, name := range slices.Sorted(maps.Keys(cfg.Disks)) {
		if local, ok := cfg.Disks[name].(config.LocalDisk); ok && local.Mount != "" {
			mounts = append(mounts, mountedDisk{name: name, mount: local.Mount, public: local.Public})
		}
	}
	slices.SortFunc(mounts, func(a, b mountedDisk) int { return len(b.mount) - len(a.mount) })
	for _, m := range mounts {
		router.Prefix(m.mount).Match([]string{http.MethodGet, http.MethodPut}, "/{path...}", mounts.serve).
			Middleware(web.MiddlewareFunc(unparsedBody)).
			Name("storage." + m.name)
	}
}

// unparsedBody leaves the request body unread for the handler, as on a route
// that [routing.Router.Handle] registers, so an upload stores the bytes it
// sent even when its content type is one the router would parse as a form.
func unparsedBody(r *web.Request, next web.Next) *web.Response {
	route := r.Route()
	route.Standard = true
	r.SetRoute(route)

	return next(r)
}

// A mountedDisk is a local disk that the application serves.
type mountedDisk struct {
	name   string
	mount  string
	public bool
}

// mountedDisks are the disks the application serves, longest mount first.
type mountedDisks []mountedDisk

// serve answers a request with the disk whose mount is the longest prefix
// of the decoded path without empty or . segments.
func (mounts mountedDisks) serve(r *web.Request) *web.Response {
	segments := slices.DeleteFunc(strings.Split(r.URL.Path, "/"), func(segment string) bool { return segment == "" || segment == "." })
	path := "/" + strings.Join(segments, "/")
	for _, m := range mounts {
		if path == m.mount {
			break
		}
		if rest, ok := strings.CutPrefix(path, m.mount+"/"); ok {
			return m.serve(r, rest)
		}
	}

	return web.Abort(http.StatusNotFound)
}

// serve answers requests for the disk's files. A public disk's files
// download without a signature. Every other request needs a temporary URL
// for its operation: a download, or an upload that PUTs the file.
func (m mountedDisk) serve(r *web.Request, path string) *web.Response {
	upload := r.Method == http.MethodPut

	query := r.URL.Query()
	if !m.public || upload || query.Has("operation") {
		operation := "download"
		if upload {
			operation = "upload"
		}
		// No ignored parameter may change what a signature allows.
		signed := *scope.Get[interface{ URLs() *urls.Generator }](r, "laravel.mountDisks").URLs()
		signed.Ignore = nil
		if !slices.Equal(query["operation"], []string{operation}) || len(query["expires"]) != 1 || signed.Verify(r.URL) != nil {
			return web.Abort(http.StatusNotFound)
		}
	}

	disk := storage.From(r).Disk(m.name)
	if !upload {
		res := web.DiskFile(disk, path)
		if query.Has("operation") {
			if value := query.Get("response-content-disposition"); value != "" {
				res.Header.Set("Content-Disposition", value)
			}
			if value := query.Get("response-content-type"); value != "" {
				res.Header.Set("Content-Type", value)
			}
		}
		if !m.public {
			res.Header.Set("Cache-Control", "private, no-store")
		}

		return res
	}

	if expected := query.Get("upload-content-type"); expected != "" && !slices.Equal(r.Header.Values("Content-Type"), []string{expected}) {
		return web.Abort(http.StatusForbidden)
	}

	// The body streams to the disk whatever its type, so it's held to
	// the limit on uploads rather than on bodies.
	limits := r.Limits()
	limits.Body = limits.Uploads
	r.SetLimits(limits)
	err := disk.WriteStream(r.Context(), path, r.Body)
	if errors.Is(err, fs.ErrInvalid) {
		return web.Abort(http.StatusNotFound)
	}
	if err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}
