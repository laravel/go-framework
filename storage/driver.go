package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"time"
)

// EntryKind selects whether [Driver.List] yields files or directories.
type EntryKind int

const (
	// EntryFiles lists regular files, excluding directories.
	EntryFiles EntryKind = iota
	// EntryDirectories lists directories, excluding files.
	EntryDirectories
)

// TemporaryURLOptions carries the response header overrides requested for a
// [TemporaryURLGenerator.TemporaryURL] call, set by [DownloadAs], [InlineAs],
// and [ContentType].
type TemporaryURLOptions struct {
	// ContentDisposition is the Content-Disposition header the signed download
	// should send, or empty when not set.
	ContentDisposition string
	// ContentType is the Content-Type header the signed download should send,
	// or empty when not set.
	ContentType string
}

// DriverFactory builds a [Driver] for a [config.CustomDisk] from its
// [config.CustomDisk.Settings].
type DriverFactory func(settings any) (Driver, error)

// Driver stores files for a custom storage disk registered with
// laravel.Registrar.StorageDriver or laravel.Options.StorageDrivers.
//
// Laravel validates paths, enforces read limits, handles HTTP downloads and
// range requests, and coordinates read-through disks on top of Driver. Every
// path passed to a Driver method is relative to the disk root, uses forward
// slashes, and has already been validated against traversal, backslashes, and
// control characters. In List, an empty directory names the disk root.
//
// Return an error matching [fs.ErrNotExist] from Open and Stat when a file
// does not exist. Delete and DeleteDirectory succeed without error when the
// target is already missing.
//
// Drivers may also implement optional interfaces for capabilities their backend
// supports natively: [RangeReader], [BatchDeleter], [DirectoryMaker],
// [DirectoryChecker], [Copier], [Renamer], [URLGenerator],
// [TemporaryURLGenerator], [TemporaryUploadURLGenerator], and [Locator].
type Driver interface {
	// Open opens path for streaming reads and returns its metadata. Return an
	// error matching [fs.ErrNotExist] when the file does not exist.
	//
	// If the returned [io.ReadCloser] also implements [io.Seeker], [File.Seek]
	// delegates to it directly; otherwise Laravel supports seeking using
	// [Metadata.Size], calling [RangeReader.OpenRange] when implemented or
	// skipping unread bytes otherwise.
	Open(ctx context.Context, path string) (io.ReadCloser, Metadata, error)

	// Write stores all bytes from r at path, replacing any existing file.
	Write(ctx context.Context, path string, r io.Reader) error

	// Stat returns the metadata of the file at path. Return an error matching
	// [fs.ErrNotExist] when the file does not exist.
	Stat(ctx context.Context, path string) (Metadata, error)

	// Delete removes the file at path. Deleting a missing file returns nil.
	Delete(ctx context.Context, path string) error

	// List yields paths of kind (files or directories) under directory,
	// relative to the disk root. An empty directory lists the root, and a
	// missing directory yields nothing.
	List(ctx context.Context, directory string, kind EntryKind, recursive bool) iter.Seq2[string, error]

	// DeleteDirectory removes the directory at path and everything inside it.
	// Deleting a missing directory returns nil. Return a [*DeleteError] when
	// some files could not be deleted.
	DeleteDirectory(ctx context.Context, path string) error
}

// RangeReader is an optional interface for a [Driver] that can read a byte
// range starting at start through end (inclusive) without downloading skipped
// bytes. [File.Seek] uses OpenRange when a caller seeks before reading, such as
// when answering an HTTP Range request.
type RangeReader interface {
	OpenRange(ctx context.Context, path string, start, end int64) (io.ReadCloser, error)
}

// BatchDeleter is an optional interface for a [Driver] that can delete multiple
// files in one request. When not implemented, [Disk.DeleteMany] deletes each
// path sequentially with [Driver.Delete].
type BatchDeleter interface {
	DeleteMany(ctx context.Context, paths []string) []DeleteFailure
}

// DirectoryMaker is an optional interface for a [Driver] that creates
// directories explicitly. When not implemented, [Disk.MakeDirectory] succeeds
// without doing anything, matching object stores without directories.
type DirectoryMaker interface {
	MakeDirectory(ctx context.Context, path string) error
}

// DirectoryChecker is an optional interface for a [Driver] that checks whether
// a directory exists natively. When not implemented, [Disk.DirectoryExists]
// checks whether [Driver.List] yields any file or subdirectory under path.
type DirectoryChecker interface {
	DirectoryExists(ctx context.Context, path string) (bool, error)
}

// Copier is an optional interface for a [Driver] that can copy a file natively
// within the same disk, replacing any existing file at destination. Return
// false, nil to fall back to streaming the bytes through [Driver.Open] and
// [Driver.Write].
type Copier interface {
	Copy(ctx context.Context, path, destination string) (bool, error)
}

// Renamer is an optional interface for a [Driver] that can move a file natively
// within the same disk, replacing any existing file at destination. Return
// false, nil to fall back to copying and deleting the original.
type Renamer interface {
	Rename(ctx context.Context, path, destination string) (bool, error)
}

// URLGenerator is an optional interface for a [Driver] that can generate public
// URLs for its files. When not implemented, [Disk.URL] returns an error
// matching [errors.ErrUnsupported].
type URLGenerator interface {
	URL(ctx context.Context, path string) (string, error)
}

// TemporaryURLGenerator is an optional interface for a [Driver] that can sign
// time-limited download URLs. When not implemented, [Disk.TemporaryURL] returns
// an error matching [errors.ErrUnsupported].
type TemporaryURLGenerator interface {
	TemporaryURL(ctx context.Context, path string, lifetime time.Duration, options TemporaryURLOptions) (string, error)
}

// TemporaryUploadURLGenerator is an optional interface for a [Driver] that can
// sign time-limited direct upload requests. contentType is non-empty when the
// caller used [Disk.TemporaryUploadURLWithType] to require a specific
// Content-Type header. When not implemented, [Disk.TemporaryUploadURL] and
// [Disk.TemporaryUploadURLWithType] return an error matching
// [errors.ErrUnsupported].
type TemporaryUploadURLGenerator interface {
	TemporaryUploadURL(ctx context.Context, path string, lifetime time.Duration, contentType string) (SignedRequest, error)
}

// Locator is an optional interface for a [Driver] that returns a canonical
// identifier for a stored object, such as "gs://bucket/path". Laravel uses it
// to stop [Disk.CopyToDisk] and [Disk.MoveToDisk] from copying or moving a file
// onto itself across two disk configurations that point at the same backend
// location. Return an empty string when no canonical identifier applies.
type Locator interface {
	Location(path string) string
}

// custom adapts a public [Driver] to the internal driver interface.
type custom struct {
	driver Driver
}

func (c *custom) open(ctx context.Context, path string) (*File, error) {
	body, meta, err := c.driver.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if body == nil {
		return nil, fmt.Errorf("storage: custom driver returned a nil reader for %s", path)
	}
	if seeker, ok := body.(io.ReadSeekCloser); ok {
		return &File{Metadata: meta, path: path, content: seeker}, nil
	}
	rangeReader, _ := c.driver.(RangeReader)

	return &File{
		Metadata: meta,
		path:     path,
		content: &customFile{
			driver:      c.driver,
			rangeReader: rangeReader,
			ctx:         ctx,
			path:        path,
			size:        meta.Size,
			body:        body,
		},
	}, nil
}

func (c *custom) stat(ctx context.Context, path string) (Metadata, error) {
	return c.driver.Stat(ctx, path)
}

func (c *custom) write(ctx context.Context, path string, r io.Reader) error {
	return c.driver.Write(ctx, path, r)
}

func (c *custom) delete(ctx context.Context, path string) error {
	return c.driver.Delete(ctx, path)
}

func (c *custom) deleteMany(ctx context.Context, paths []string) []DeleteFailure {
	if deleter, ok := c.driver.(BatchDeleter); ok {
		return deleter.DeleteMany(ctx, paths)
	}
	var failures []DeleteFailure
	for _, path := range paths {
		if err := c.driver.Delete(ctx, path); err != nil {
			failures = append(failures, DeleteFailure{Path: path, Err: err})
		}
	}

	return failures
}

func (c *custom) list(ctx context.Context, directory string, recursive, directories bool) iter.Seq2[string, error] {
	kind := EntryFiles
	if directories {
		kind = EntryDirectories
	}

	return c.driver.List(ctx, directory, kind, recursive)
}

func (c *custom) makeDirectory(ctx context.Context, path string) error {
	if maker, ok := c.driver.(DirectoryMaker); ok {
		return maker.MakeDirectory(ctx, path)
	}

	return nil
}

func (c *custom) directoryExists(ctx context.Context, path string) (bool, error) {
	if checker, ok := c.driver.(DirectoryChecker); ok {
		return checker.DirectoryExists(ctx, path)
	}
	for _, err := range c.driver.List(ctx, path, EntryFiles, true) {
		if err != nil {
			return false, err
		}

		return true, nil
	}
	for _, err := range c.driver.List(ctx, path, EntryDirectories, false) {
		if err != nil {
			return false, err
		}

		return true, nil
	}

	return false, nil
}

func (c *custom) deleteDirectory(ctx context.Context, path string) error {
	return c.driver.DeleteDirectory(ctx, path)
}

// customFile adds [io.Seeker] on top of a custom [Driver]'s [io.ReadCloser].
// Sequential reads stream directly from the initial reader; seeks use
// [RangeReader] when implemented, or skip unread bytes and reopen on backward
// seeks otherwise.
type customFile struct {
	driver      Driver
	rangeReader RangeReader
	ctx         context.Context
	path        string
	size        int64
	offset      int64
	body        io.ReadCloser
	bodyAt      int64
}

func (f *customFile) Read(p []byte) (int, error) {
	if f.size >= 0 && f.offset >= f.size {
		return 0, io.EOF
	}
	if f.body != nil && f.bodyAt != f.offset {
		if f.rangeReader != nil || f.offset < f.bodyAt {
			f.body.Close()
			f.body = nil
		} else {
			n, err := io.CopyN(io.Discard, f.body, f.offset-f.bodyAt)
			f.bodyAt += n
			if err != nil {
				if errors.Is(err, io.EOF) {
					return 0, io.ErrUnexpectedEOF
				}

				return 0, err
			}
		}
	}
	if f.body == nil {
		if f.rangeReader != nil && f.offset > 0 {
			rc, err := f.rangeReader.OpenRange(f.ctx, f.path, f.offset, f.size-1)
			if err != nil {
				return 0, err
			}
			if rc == nil {
				return 0, fmt.Errorf("storage: custom driver returned a nil reader for %s", f.path)
			}
			f.body, f.bodyAt = rc, f.offset
		} else {
			rc, _, err := f.driver.Open(f.ctx, f.path)
			if err != nil {
				return 0, err
			}
			if rc == nil {
				return 0, fmt.Errorf("storage: custom driver returned a nil reader for %s", f.path)
			}
			f.body, f.bodyAt = rc, 0
			if f.offset > 0 {
				n, err := io.CopyN(io.Discard, f.body, f.offset)
				f.bodyAt += n
				if err != nil {
					if errors.Is(err, io.EOF) {
						return 0, io.ErrUnexpectedEOF
					}

					return 0, err
				}
			}
		}
	}

	n, err := f.body.Read(p)
	f.offset += int64(n)
	f.bodyAt += int64(n)
	if errors.Is(err, io.EOF) && f.size >= 0 && f.offset < f.size {
		err = io.ErrUnexpectedEOF
	}

	return n, err
}

func (f *customFile) Seek(offset int64, whence int) (int64, error) {
	if f.size < 0 {
		return 0, fmt.Errorf("storage: can't seek %s without a known file size: %w", f.path, errors.ErrUnsupported)
	}
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += f.offset
	case io.SeekEnd:
		offset += f.size
	default:
		return 0, errors.New("storage: invalid seek whence")
	}
	if offset < 0 {
		return 0, errors.New("storage: seek before the start of the file")
	}
	f.offset = offset

	return offset, nil
}

func (f *customFile) Close() error {
	if f.body == nil {
		return nil
	}
	err := f.body.Close()
	f.body = nil

	return err
}
