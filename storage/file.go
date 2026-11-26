package storage

import (
	"context"
	"io"
	"io/fs"
	"path"
	"time"
)

// Metadata describes the attributes of a stored file.
type Metadata struct {
	// Size is the file length in bytes.
	Size int64
	// ContentType is derived from the file extension or storage service
	// metadata rather than inspecting file contents, so do not rely on it to
	// validate untrusted uploads. It is empty when neither provides a type.
	ContentType string
	// LastModified is when the file was last modified, or the zero time if the
	// disk does not report one.
	LastModified time.Time
}

// File is an open stored file supporting streaming reads and seeking. Seeking
// repositions without downloading skipped bytes, so [net/http.ServeContent] can
// answer range requests without reading the whole file.
type File struct {
	Metadata

	path    string
	content io.ReadSeekCloser
}

// Read reads up to len(p) bytes from the file into p.
func (f *File) Read(p []byte) (int, error) {
	return f.content.Read(p)
}

// Seek sets the offset for the next Read, following [io.Seeker].
func (f *File) Seek(offset int64, whence int) (int64, error) {
	return f.content.Seek(offset, whence)
}

// Close closes the underlying file or HTTP stream.
func (f *File) Close() error {
	return f.content.Close()
}

// Stat returns an [fs.FileInfo] describing f, implementing [fs.File].
func (f *File) Stat() (fs.FileInfo, error) {
	return fileInfo{name: path.Base(f.path), metadata: f.Metadata}, nil
}

type fileInfo struct {
	name     string
	metadata Metadata
}

func (info fileInfo) Name() string       { return info.name }
func (info fileInfo) Size() int64        { return info.metadata.Size }
func (info fileInfo) Mode() fs.FileMode  { return 0o444 }
func (info fileInfo) ModTime() time.Time { return info.metadata.LastModified }
func (info fileInfo) IsDir() bool        { return false }
func (info fileInfo) Sys() any           { return nil }

// Open implements [fs.FS] so a [*Disk] works with [fs.ReadFile], mail
// attachments, and other standard library helpers. Open opens regular files
// only, not directories, and reads without a context deadline. In HTTP
// handlers, prefer [Disk.ReadStream] so reads respect the request context.
// Open returns an error if called on a lazy disk from [Use].
func (d *Disk) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) || name == "." {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if d.driver == nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errUnresolved}
	}
	file, err := d.ReadStream(context.Background(), name)
	if err != nil {
		return nil, err
	}

	return file, nil
}
