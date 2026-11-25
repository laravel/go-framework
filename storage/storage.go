// Package storage keeps files on named disks: directories on the server and
// buckets in S3-compatible object storage, behind one API.
//
// [From] returns the default disk of the application that a context
// carries, and its Disk method the other disks by name:
//
//	err := storage.From(ctx).Put(ctx, "reports/monthly.csv", report)
//
//	url, err := storage.From(r).Disk("public").URL(r, "avatars/1.png")
//
// config.Filesystems describes the disks. Paths are relative to a disk's
// root and use slashes. Reading a file that isn't there fails with an error
// that matches [fs.ErrNotExist], and a path that starts with a slash or has
// a .. segment fails with one that matches [fs.ErrInvalid].
package storage

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.laravel.com/config"
	"go.laravel.com/urls"
)

// ErrTooLarge means a file is larger than [Disk.Get] reads into memory.
var ErrTooLarge = errors.New("storage: file is too large to read into memory")

// errUnresolved is the error of a method without a context on a disk from
// [Use], which finds its disk only in a call's context.
var errUnresolved = errors.New("storage: a disk from storage.Use finds its disk in each call's context, so this method needs a disk from storage.From(ctx)")

// MaxGet is the most bytes [Disk.Get] and [Disk.JSON] read.
const MaxGet = 8 << 20

// A Disk is where files are kept: a directory, an S3 bucket, or a primary
// disk that reads through to a fallback. It's safe for concurrent use.
type Disk struct {
	name   string
	driver driver
	disks  *disks
	urls   *urls.Generator
}

// disks are an application's disks, which every [Disk] it returns shares.
type disks struct {
	named    map[string]driver
	basePath string
	logger   *slog.Logger
}

// From returns the default disk of the application that ctx carries, which
// FILESYSTEM_DISK names. Its Disk method returns the others:
//
//	link, err := storage.From(r).Disk("public").URL(r, "avatars/1.png")
//
// Local disks' URLs start at the host of the request that ctx is for, or
// at APP_URL outside a request.
func From(ctx context.Context) *Disk {
	return from(ctx, "storage.From")
}

// New returns the default disk of the application that cfg describes, from
// which [Disk.Disk] reaches the others. Relative roots resolve against
// basePath, and logger receives the problems a read-through disk works
// around. Local disks have URLs once [Disk.WithURLs] gives them a
// generator, as [From] does.
//
// It fails when a disk's settings are invalid, with every problem in one
// error.
func New(cfg config.Filesystems, basePath string, logger *slog.Logger) (*Disk, error) {
	set := &disks{named: map[string]driver{}, basePath: basePath, logger: logger}
	var problems []error

	mounts := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Disks)) {
		local, ok := cfg.Disks[name].(config.LocalDisk)
		if !ok || local.Mount == "" {
			continue
		}
		if err := checkMount(local.Mount); err != nil {
			problems = append(problems, fmt.Errorf("storage: the %s disk: %w", name, err))
		}
		if other, taken := mounts[local.Mount]; taken {
			problems = append(problems, fmt.Errorf("storage: the %s and %s disks both mount %s: give one of them another mount", other, name, local.Mount))
		}
		mounts[local.Mount] = name
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Disks)) {
		if _, err := set.resolve(cfg.Disks, name, nil); err != nil {
			problems = append(problems, fmt.Errorf("storage: %w", err))
		}
	}
	if _, ok := cfg.Disks[cfg.Default]; !ok {
		problems = append(problems, fmt.Errorf("storage: FILESYSTEM_DISK is set to %q, which isn't a disk in config.Filesystems.Disks", cfg.Default))
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}

	return &Disk{name: cfg.Default, driver: set.named[cfg.Default], disks: set}, nil
}

// resolve opens the named disk, after the disks a read-through disk reads
// from.
func (set *disks) resolve(cfg map[string]config.Disk, name string, visiting []string) (driver, error) {
	if opened, ok := set.named[name]; ok {
		return opened, nil
	}
	if slices.Contains(visiting, name) {
		return nil, fmt.Errorf("a read-through cycle reaches the %s disk again", name)
	}
	disk, ok := cfg[name]
	if !ok {
		return nil, fmt.Errorf("there's no disk named %s in config.Filesystems.Disks", name)
	}

	opened, err := set.open(disk, func(other string) (driver, error) {
		return set.resolve(cfg, other, append(visiting, name))
	})
	if err != nil {
		return nil, fmt.Errorf("the %s disk: %w", name, err)
	}
	set.named[name] = opened

	return opened, nil
}

func (set *disks) open(disk config.Disk, named func(name string) (driver, error)) (driver, error) {
	switch disk := disk.(type) {
	case config.LocalDisk:
		if disk.Root == "" {
			return nil, errors.New("a local disk needs a root")
		}
		root := disk.Root
		if !filepath.IsAbs(root) {
			root = filepath.Join(set.basePath, root)
		}

		return &local{root: root, mount: disk.Mount, public: disk.Public}, nil
	case config.S3Disk:
		return newS3(disk)
	case config.CloudDisk:
		return newCloud(disk)
	case config.ReadThroughDisk:
		primary, err := named(disk.Primary)
		if err != nil {
			return nil, err
		}
		fallback, err := named(disk.Fallback)
		if err != nil {
			return nil, err
		}

		return &readThrough{primary: primary, fallback: fallback, promotion: disk.Promotion, logger: set.logger}, nil
	}

	return nil, fmt.Errorf("%T isn't a kind of disk", disk)
}

// checkMount reports a mount that isn't a plain path below the root.
func checkMount(mount string) error {
	segments := strings.Split(mount, "/")
	bad := !strings.HasPrefix(mount, "/") || strings.HasSuffix(mount, "/") || strings.ContainsAny(mount, "?#%{}\\") ||
		slices.ContainsFunc(segments[1:], func(segment string) bool { return segment == "" || segment == "." || segment == ".." })
	if bad {
		return fmt.Errorf("the mount %q isn't a URL path below the root, such as /storage", mount)
	}

	return nil
}

// Disk returns the application's disk named name. It panics when
// config.Filesystems.Disks has no disk of that name.
func (d *Disk) Disk(name string) *Disk {
	if d.driver == nil {
		return Use(name)
	}
	opened, ok := d.disks.named[name]
	if !ok {
		panic(fmt.Sprintf("storage: there's no disk named %s in config.Filesystems.Disks", name))
	}

	return &Disk{name: name, driver: opened, disks: d.disks, urls: d.urls}
}

// Build returns a disk that the configuration doesn't define, such as a
// directory a command receives as an argument. A read-through disk may
// name the application's disks. A built disk isn't served, so it can't
// have a mount or URLs, but web.DiskDownload can still send its files.
func (d *Disk) Build(disk config.Disk) (*Disk, error) {
	if d.driver == nil {
		return nil, errUnresolved
	}
	if local, ok := disk.(config.LocalDisk); ok && local.Mount != "" {
		return nil, errors.New("storage: a built disk isn't served, so it can't have a mount")
	}
	opened, err := d.disks.open(disk, func(name string) (driver, error) {
		if named, ok := d.disks.named[name]; ok {
			return named, nil
		}

		return nil, fmt.Errorf("there's no disk named %s in config.Filesystems.Disks", name)
	})
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}

	return &Disk{driver: opened, disks: d.disks, urls: d.urls}, nil
}

// WithURLs returns a copy of d whose URLs, and those of the disks it
// reaches, start at g's root and are signed with g's key. [From] returns
// disks with the generator of ctx's application.
func (d *Disk) WithURLs(g *urls.Generator) *Disk {
	clone := *d
	clone.urls = g

	return &clone
}

// ReadStream opens a file for reading, whatever its size. Close it when
// you're done. On a read-through disk, a file read from the fallback is
// copied to the primary first, as the disk's promotion says.
func (d *Disk) ReadStream(ctx context.Context, path string) (*File, error) {
	d = d.in(ctx)
	path, err := clean("open", path, false)
	if err != nil {
		return nil, err
	}

	return d.driver.open(ctx, path)
}

// WriteStream writes what r reads to path, replacing any file there. A
// local disk replaces the file only once r is read to its end, so a reader
// never sees half a file, and only the application's user may read the
// files of a disk that isn't Public. An S3 disk sends a stream over 8 MiB
// in 8 MiB parts.
func (d *Disk) WriteStream(ctx context.Context, path string, r io.Reader) error {
	d = d.in(ctx)
	path, err := clean("write", path, false)
	if err != nil {
		return err
	}

	return d.driver.write(ctx, path, r)
}

// Put writes contents to path, replacing any file there.
func (d *Disk) Put(ctx context.Context, path string, contents []byte) error {
	return d.WriteStream(ctx, path, bytes.NewReader(contents))
}

// Get reads a file of up to [MaxGet] bytes into memory. A larger file fails
// with [ErrTooLarge]: read it with [Disk.GetWithLimit] or [Disk.ReadStream].
func (d *Disk) Get(ctx context.Context, path string) ([]byte, error) {
	return d.GetWithLimit(ctx, path, MaxGet)
}

// GetWithLimit reads a file of up to limit bytes into memory. A larger
// file, or one that grows past limit as it's read, fails with
// [ErrTooLarge].
func (d *Disk) GetWithLimit(ctx context.Context, path string, limit int64) ([]byte, error) {
	file, err := d.ReadStream(ctx, path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if file.Size > limit {
		return nil, fmt.Errorf("%w: %s is %d bytes, over the limit of %d", ErrTooLarge, path, file.Size, limit)
	}
	contents, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(contents)) > limit {
		return nil, fmt.Errorf("%w: %s grew past the limit of %d bytes", ErrTooLarge, path, limit)
	}

	return contents, nil
}

// JSON decodes a JSON file of up to [MaxGet] bytes into dst.
func (d *Disk) JSON(ctx context.Context, path string, dst any) error {
	contents, err := d.Get(ctx, path)
	if err != nil {
		return err
	}

	return json.Unmarshal(contents, dst)
}

// Metadata returns a file's size, content type, and last modification.
func (d *Disk) Metadata(ctx context.Context, path string) (Metadata, error) {
	d = d.in(ctx)
	path, err := clean("stat", path, false)
	if err != nil {
		return Metadata{}, err
	}

	return d.driver.stat(ctx, path)
}

// Exists reports whether there's a file at path.
func (d *Disk) Exists(ctx context.Context, path string) (bool, error) {
	_, err := d.Metadata(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	return err == nil, err
}

// Missing reports whether there's no file at path.
func (d *Disk) Missing(ctx context.Context, path string) (bool, error) {
	exists, err := d.Exists(ctx, path)

	return !exists, err
}

// Size returns a file's size in bytes.
func (d *Disk) Size(ctx context.Context, path string) (int64, error) {
	metadata, err := d.Metadata(ctx, path)

	return metadata.Size, err
}

// LastModified returns when a file last changed.
func (d *Disk) LastModified(ctx context.Context, path string) (time.Time, error) {
	metadata, err := d.Metadata(ctx, path)

	return metadata.LastModified, err
}

// MimeType returns a file's content type, which comes from its name or the
// storage service, not from its contents. It's "" when neither says.
func (d *Disk) MimeType(ctx context.Context, path string) (string, error) {
	metadata, err := d.Metadata(ctx, path)

	return metadata.ContentType, err
}

// Delete removes a file. Deleting a file that isn't there succeeds.
func (d *Disk) Delete(ctx context.Context, path string) error {
	d = d.in(ctx)
	path, err := clean("delete", path, false)
	if err != nil {
		return err
	}

	return d.driver.delete(ctx, path)
}

// Files returns the files in a directory. "" is the disk's root.
func (d *Disk) Files(ctx context.Context, directory string) iter.Seq2[string, error] {
	return d.list(ctx, directory, false, false)
}

// AllFiles returns the files in a directory and its subdirectories.
func (d *Disk) AllFiles(ctx context.Context, directory string) iter.Seq2[string, error] {
	return d.list(ctx, directory, true, false)
}

// Directories returns the directories in a directory.
func (d *Disk) Directories(ctx context.Context, directory string) iter.Seq2[string, error] {
	return d.list(ctx, directory, false, true)
}

// AllDirectories returns the directories in a directory and its
// subdirectories.
func (d *Disk) AllDirectories(ctx context.Context, directory string) iter.Seq2[string, error] {
	return d.list(ctx, directory, true, true)
}

func (d *Disk) list(ctx context.Context, directory string, recursive, directories bool) iter.Seq2[string, error] {
	d = d.in(ctx)
	directory, err := clean("list", directory, true)
	if err != nil {
		return func(yield func(string, error) bool) { yield("", err) }
	}

	return d.driver.list(ctx, directory, recursive, directories)
}

// MakeDirectory creates a directory, and the directories above it.
func (d *Disk) MakeDirectory(ctx context.Context, path string) error {
	d = d.in(ctx)
	path, err := clean("mkdir", path, false)
	if err != nil {
		return err
	}

	return d.driver.makeDirectory(ctx, path)
}

// DirectoryExists reports whether there's a directory at path.
func (d *Disk) DirectoryExists(ctx context.Context, path string) (bool, error) {
	d = d.in(ctx)
	path, err := clean("stat", path, false)
	if err != nil {
		return false, err
	}

	return d.driver.directoryExists(ctx, path)
}

// DeleteDirectory removes a directory and everything in it.
func (d *Disk) DeleteDirectory(ctx context.Context, path string) error {
	d = d.in(ctx)
	path, err := clean("delete", path, false)
	if err != nil {
		return err
	}

	return d.driver.deleteDirectory(ctx, path)
}

// URL returns a file's public URL. A public local disk's URL is under its
// mount, an S3 disk's under config.S3Disk.URL or its bucket's URL, and a
// public Laravel Cloud bucket's under config.CloudDisk.URL. A read-through
// disk uses the disk that has the file. Other disks, such as a private
// Laravel Cloud bucket, fail with an error that matches
// [errors.ErrUnsupported].
func (d *Disk) URL(ctx context.Context, path string) (string, error) {
	d = d.in(ctx)
	path, err := clean("url", path, false)
	if err != nil {
		return "", err
	}
	store, err := storeOf(ctx, d.driver, path)
	if err != nil {
		return "", err
	}

	switch store := store.(type) {
	case *local:
		if !store.public || !d.serves(store) {
			return "", fmt.Errorf("storage: the %s disk has no public URLs: %w", d.label(), errors.ErrUnsupported)
		}

		return d.urls.To(store.mount + "/" + escapePath(path)), nil
	case *s3:
		if store.private {
			return "", fmt.Errorf("storage: the %s disk is a private bucket, so its files have only temporary URLs: %w", d.label(), errors.ErrUnsupported)
		}

		return store.publicURL() + "/" + escapePath(path), nil
	case unavailable:
		return "", store.err
	}

	return "", fmt.Errorf("storage: the %s disk has no public URLs: %w", d.label(), errors.ErrUnsupported)
}

// TemporaryURL returns a URL that downloads a file until lifetime has
// passed. On a local disk, the application signs the URL with its key and
// serves the file from the disk's mount, so the disk needs one. On S3, the
// URL is presigned, and takes the browser straight to the bucket.
func (d *Disk) TemporaryURL(ctx context.Context, path string, lifetime time.Duration) (string, error) {
	d = d.in(ctx)
	path, err := clean("url", path, false)
	if err != nil {
		return "", err
	}
	store, err := storeOf(ctx, d.driver, path)
	if err != nil {
		return "", err
	}
	request, err := d.sign(ctx, store, path, lifetime, false)

	return request.URL, err
}

// TemporaryUploadURL returns a request that uploads a file to path until
// lifetime has passed, so a browser may send a large file, such as a video,
// straight to the disk. Send the URL, method, and headers to the browser,
// which must send them unchanged. A read-through disk uploads to its
// primary.
func (d *Disk) TemporaryUploadURL(ctx context.Context, path string, lifetime time.Duration) (SignedRequest, error) {
	d = d.in(ctx)
	path, err := clean("url", path, false)
	if err != nil {
		return SignedRequest{}, err
	}

	return d.sign(ctx, writeStore(d.driver), path, lifetime, true)
}

// A SignedRequest is a request that a browser sends to a disk without the
// application's help.
type SignedRequest struct {
	URL    string
	Method string
	Header http.Header
}

func (d *Disk) sign(ctx context.Context, store driver, path string, lifetime time.Duration, upload bool) (SignedRequest, error) {
	method, operation := http.MethodGet, "download"
	if upload {
		method, operation = http.MethodPut, "upload"
	}

	switch store := store.(type) {
	case *local:
		if !d.serves(store) {
			return SignedRequest{}, fmt.Errorf("storage: the %s disk has no mount, so it can't have temporary URLs: %w", d.label(), errors.ErrUnsupported)
		}
		link, err := d.urls.TemporarySignedURL(store.mount+"/"+escapePath(path), lifetime, url.Values{"operation": {operation}})

		return SignedRequest{URL: link, Method: method, Header: http.Header{}}, err
	case *s3:
		return store.presign(ctx, method, path, lifetime)
	case unavailable:
		return SignedRequest{}, store.err
	}

	return SignedRequest{}, fmt.Errorf("storage: the %s disk can't have temporary URLs: %w", d.label(), errors.ErrUnsupported)
}

// serves reports whether the application serves store's files at its
// mount, which only its named disks are.
func (d *Disk) serves(store *local) bool {
	if store.mount == "" || d.urls == nil {
		return false
	}
	for _, opened := range d.disks.named {
		if opened == store {
			return true
		}
	}

	return false
}

func (d *Disk) label() string {
	if d.name == "" {
		return "built"
	}

	return d.name
}

// driver is where a disk keeps its files. Paths are clean by the time they
// arrive.
type driver interface {
	open(ctx context.Context, path string) (*File, error)
	stat(ctx context.Context, path string) (Metadata, error)
	write(ctx context.Context, path string, r io.Reader) error
	delete(ctx context.Context, path string) error
	list(ctx context.Context, directory string, recursive, directories bool) iter.Seq2[string, error]
	makeDirectory(ctx context.Context, path string) error
	directoryExists(ctx context.Context, path string) (bool, error)
	deleteDirectory(ctx context.Context, path string) error
}

// unavailable is a disk that can't work, which fails each operation with
// err.
type unavailable struct {
	err error
}

func (u unavailable) open(context.Context, string) (*File, error)    { return nil, u.err }
func (u unavailable) stat(context.Context, string) (Metadata, error) { return Metadata{}, u.err }
func (u unavailable) write(context.Context, string, io.Reader) error { return u.err }
func (u unavailable) delete(context.Context, string) error           { return u.err }
func (u unavailable) makeDirectory(context.Context, string) error    { return u.err }
func (u unavailable) deleteDirectory(context.Context, string) error  { return u.err }
func (u unavailable) directoryExists(context.Context, string) (bool, error) {
	return false, u.err
}
func (u unavailable) list(context.Context, string, bool, bool) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) { yield("", u.err) }
}

// storeOf returns the local or S3 disk that holds the file at path: on a
// read-through disk, the primary when the file is there, and the fallback
// otherwise.
func storeOf(ctx context.Context, d driver, path string) (driver, error) {
	through, ok := d.(*readThrough)
	if !ok {
		return d, nil
	}
	if _, err := through.primary.stat(ctx, path); err == nil {
		return storeOf(ctx, through.primary, path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	return storeOf(ctx, through.fallback, path)
}

// writeStore returns the local or S3 disk that writes land on.
func writeStore(d driver) driver {
	if through, ok := d.(*readThrough); ok {
		return writeStore(through.primary)
	}

	return d
}

// temporaryPrefix starts the names of files a local disk is still writing.
const temporaryPrefix = ".laravel-storage-"

// clean returns path without empty and . segments, or an error that
// matches [fs.ErrInvalid] when it starts with a slash, climbs with .., or
// has a backslash or a control character. Only a directory may be empty,
// for the disk's root.
func clean(op, path string, directory bool) (string, error) {
	invalid := func(reason string) (string, error) {
		return "", &fs.PathError{Op: op, Path: path, Err: fmt.Errorf("%w: %s", fs.ErrInvalid, reason)}
	}
	if strings.HasPrefix(path, "/") || strings.ContainsFunc(path, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return invalid("storage paths are relative, with no backslashes or control characters")
	}

	var segments []string
	for segment := range strings.SplitSeq(path, "/") {
		switch {
		case segment == "" || segment == ".":
		case segment == "..":
			return invalid("storage paths can't climb with ..")
		case strings.HasPrefix(segment, temporaryPrefix):
			return invalid("the " + temporaryPrefix + " prefix is kept for files that are still being written")
		default:
			segments = append(segments, segment)
		}
	}
	if len(segments) == 0 && !directory {
		return invalid("the path names no file")
	}

	return strings.Join(segments, "/"), nil
}

// escapePath escapes each of path's segments for a URL.
func escapePath(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}

	return strings.Join(segments, "/")
}
