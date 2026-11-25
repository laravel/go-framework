package web

import (
	"cmp"
	"errors"
	"io/fs"
	"net/http"
	"path"

	"go.laravel.com/storage"
)

// DiskFile returns a file on a storage disk, shown in the browser, such as
// a PDF or an image:
//
//	return web.DiskFile(storage.From(r), "reports/monthly.pdf")
//
// Its content type is the one the disk reports unless you set the
// Content-Type header. The response answers range and conditional requests,
// and a path that names no file is a 404. The browser may not run what the
// file holds, so a stored HTML file can't run scripts on your site.
func DiskFile(disk *storage.Disk, path string) *Response {
	return diskResponse(disk, path, "inline", "")
}

// DiskDownload returns a file on a storage disk as a download, which the
// browser saves under name, or under the last segment of path when name is
// "". It answers as [DiskFile] does:
//
//	return web.DiskDownload(storage.From(r), fmt.Sprintf("invoices/%d.pdf", invoice.ID), "Invoice.pdf")
//
// Every download goes through your handler, so check that the visitor may
// have the file first.
func DiskDownload(disk *storage.Disk, path, name string) *Response {
	return diskResponse(disk, path, "attachment", name)
}

func diskResponse(disk *storage.Disk, file, kind, name string) *Response {
	name = cmp.Or(name, path.Base(file))
	res := newResponse("", nil)
	res.Header.Set("Content-Disposition", contentDisposition(kind, name))

	return res.Then(func(r *Request, res *Response) error {
		opened, err := disk.ReadStream(r.Context(), file)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return &Error{Status: http.StatusNotFound, Err: err}
		}
		if err != nil {
			return err
		}
		r.OnFinish(func() { opened.Close() })

		if res.Header.Get("Content-Type") == "" {
			res.Header.Set("Content-Type", cmp.Or(opened.ContentType, "application/octet-stream"))
		}
		res.Header.Set("X-Content-Type-Options", "nosniff")
		res.Header.Set("Content-Security-Policy", "sandbox; default-src 'none'")
		res.stream = func(w http.ResponseWriter, r *Request) {
			serveContent(w, r, name, opened.LastModified, opened)
		}

		return nil
	})
}
