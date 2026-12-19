package web

import (
	"cmp"
	"errors"
	"io/fs"
	"net/http"
	"path"

	"go.laravel.com/internal/disposition"
	"go.laravel.com/storage"
)

// DiskFile streams a file from disk for inline display in the browser, such as
// a PDF or image:
//
//	return web.DiskFile(storage.From(r), "reports/monthly.pdf")
//
// DiskFile uses the content type reported by disk unless you set Content-Type
// on the response. It supports HTTP Range and conditional requests, returns
// 404 Not Found when path does not exist, and sets a sandboxed
// Content-Security-Policy header so stored HTML cannot execute scripts on your
// origin.
func DiskFile(disk *storage.Disk, path string) *Response {
	return diskResponse(disk, path, "inline", "")
}

// DiskDownload streams a file from disk as a browser download saved under
// name, or under the base name of path when name is empty. Range requests,
// conditional requests, and error handling behave like [DiskFile]:
//
//	return web.DiskDownload(storage.From(r), fmt.Sprintf("invoices/%d.pdf", invoice.ID), "Invoice.pdf")
//
// Authorize the visitor before returning DiskDownload.
func DiskDownload(disk *storage.Disk, path, name string) *Response {
	return diskResponse(disk, path, "attachment", name)
}

func diskResponse(disk *storage.Disk, file, kind, name string) *Response {
	name = cmp.Or(name, path.Base(file))
	res := newResponse("", nil)
	res.Header.Set("Content-Disposition", disposition.Format(kind, name))

	return res.Then(func(r *Request, res *Response) error {
		opened, err := disk.ReadStream(r.Context(), file)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return &Error{Status: http.StatusNotFound, Err: err}
		}
		if err != nil {
			return err
		}
		r.AfterResponse(func() { opened.Close() })

		if res.Header.Get("Content-Type") == "" {
			res.Header.Set("Content-Type", cmp.Or(opened.ContentType, "application/octet-stream"))
		}
		res.Header.Set("X-Content-Type-Options", "nosniff")
		res.Header.Set("Content-Security-Policy", "sandbox; default-src 'none'")
		res.stream = func(w http.ResponseWriter, r *Request, status int) {
			serveContent(w, r, status, name, opened.LastModified, opened)
		}

		return nil
	})
}
