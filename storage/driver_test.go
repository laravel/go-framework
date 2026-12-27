package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/storage"
)

type memoryFile struct {
	data         []byte
	contentType  string
	lastModified time.Time
}

// memoryBackend holds files in memory so two disk instances can share one
// backend to test cross-disk aliases.
type memoryBackend struct {
	mu          sync.Mutex
	files       map[string]memoryFile
	dirs        map[string]bool
	failDeletes map[string]error
}

func newMemoryBackend() *memoryBackend {
	return &memoryBackend{
		files:       map[string]memoryFile{},
		dirs:        map[string]bool{},
		failDeletes: map[string]error{},
	}
}

// minimalDriver implements only the six required methods of [storage.Driver].
type minimalDriver struct {
	backend *memoryBackend
	prefix  string
	// unknownSize reports Metadata.Size = -1 when true.
	unknownSize bool
	// returnNilReader causes Open to return a nil io.ReadCloser.
	returnNilReader bool
}

func (d *minimalDriver) key(path string) string {
	if d.prefix == "" {
		return path
	}
	if path == "" {
		return d.prefix
	}

	return d.prefix + "/" + path
}

func (d *minimalDriver) Open(_ context.Context, path string) (io.ReadCloser, storage.Metadata, error) {
	if d.returnNilReader {
		return nil, storage.Metadata{}, nil
	}
	d.backend.mu.Lock()
	file, ok := d.backend.files[d.key(path)]
	d.backend.mu.Unlock()
	if !ok {
		return nil, storage.Metadata{}, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	data := slices.Clone(file.data)
	size := int64(len(data))
	if d.unknownSize {
		size = -1
	}

	return io.NopCloser(bytes.NewReader(data)), storage.Metadata{
		Size:         size,
		ContentType:  file.contentType,
		LastModified: file.lastModified,
	}, nil
}

func (d *minimalDriver) Write(_ context.Context, path string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	contentType := "application/octet-stream"
	if strings.HasSuffix(path, ".txt") {
		contentType = "text/plain; charset=utf-8"
	} else if strings.HasSuffix(path, ".json") {
		contentType = "application/json"
	}
	d.backend.mu.Lock()
	d.backend.files[d.key(path)] = memoryFile{
		data:         data,
		contentType:  contentType,
		lastModified: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
	}
	d.backend.mu.Unlock()

	return nil
}

func (d *minimalDriver) Stat(_ context.Context, path string) (storage.Metadata, error) {
	d.backend.mu.Lock()
	file, ok := d.backend.files[d.key(path)]
	d.backend.mu.Unlock()
	if !ok {
		return storage.Metadata{}, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}

	return storage.Metadata{
		Size:         int64(len(file.data)),
		ContentType:  file.contentType,
		LastModified: file.lastModified,
	}, nil
}

func (d *minimalDriver) Delete(_ context.Context, path string) error {
	d.backend.mu.Lock()
	defer d.backend.mu.Unlock()
	if err := d.backend.failDeletes[path]; err != nil {
		return err
	}
	delete(d.backend.files, d.key(path))

	return nil
}

func (d *minimalDriver) List(_ context.Context, directory string, kind storage.EntryKind, recursive bool) iter.Seq2[string, error] {
	d.backend.mu.Lock()
	keys := slices.Sorted(maps.Keys(d.backend.files))
	dirs := slices.Sorted(maps.Keys(d.backend.dirs))
	d.backend.mu.Unlock()

	prefix := ""
	if d.prefix != "" {
		prefix = d.prefix + "/"
	}
	dirPrefix := ""
	if directory != "" {
		dirPrefix = directory + "/"
	}

	var entries []string
	seenDirs := map[string]bool{}
	for _, fullKey := range keys {
		rel, ok := strings.CutPrefix(fullKey, prefix)
		if !ok {
			continue
		}
		rest, ok := strings.CutPrefix(rel, dirPrefix)
		if !ok || rest == "" {
			continue
		}
		if kind == storage.EntryFiles {
			if recursive || !strings.Contains(rest, "/") {
				entries = append(entries, rel)
			}
			continue
		}
		parts := strings.Split(rest, "/")
		for i := 0; i < len(parts)-1; i++ {
			if !recursive && i > 0 {
				break
			}
			sub := dirPrefix + strings.Join(parts[:i+1], "/")
			if !seenDirs[sub] {
				seenDirs[sub] = true
				entries = append(entries, sub)
			}
		}
	}
	if kind == storage.EntryDirectories {
		for _, fullDir := range dirs {
			rel, ok := strings.CutPrefix(fullDir, prefix)
			if !ok {
				continue
			}
			rest, ok := strings.CutPrefix(rel, dirPrefix)
			if !ok || rest == "" {
				continue
			}
			if !recursive && strings.Contains(rest, "/") {
				continue
			}
			if !seenDirs[rel] {
				seenDirs[rel] = true
				entries = append(entries, rel)
			}
		}
	}
	slices.Sort(entries)

	return func(yield func(string, error) bool) {
		for _, entry := range entries {
			if !yield(entry, nil) {
				return
			}
		}
	}
}

func (d *minimalDriver) DeleteDirectory(_ context.Context, path string) error {
	d.backend.mu.Lock()
	defer d.backend.mu.Unlock()
	dirKey := d.key(path)
	dirPrefix := dirKey + "/"
	for k := range d.backend.files {
		if strings.HasPrefix(k, dirPrefix) {
			delete(d.backend.files, k)
		}
	}
	for k := range d.backend.dirs {
		if k == dirKey || strings.HasPrefix(k, dirPrefix) {
			delete(d.backend.dirs, k)
		}
	}

	return nil
}

// fullDriver embeds minimalDriver and implements every optional capability
// interface in package storage.
type fullDriver struct {
	*minimalDriver
	bucket           string
	allowNativeCopy  bool
	allowNativeMove  bool
	mu               sync.Mutex
	openRanges       [][2]int64
	deleteManyCalls  int
	copyCalls        int
	renameCalls      int
	deleteCalls      int
	makeDirCalls     int
	dirExistsCalls   int
	lastTempOptions  storage.TemporaryURLOptions
	lastTempLifetime time.Duration
	lastUploadType   string
}

func (d *fullDriver) Delete(ctx context.Context, path string) error {
	d.mu.Lock()
	d.deleteCalls++
	d.mu.Unlock()

	return d.minimalDriver.Delete(ctx, path)
}

func (d *fullDriver) OpenRange(_ context.Context, path string, start, end int64) (io.ReadCloser, error) {
	d.mu.Lock()
	d.openRanges = append(d.openRanges, [2]int64{start, end})
	d.mu.Unlock()

	d.backend.mu.Lock()
	file, ok := d.backend.files[d.key(path)]
	d.backend.mu.Unlock()
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	if start >= int64(len(file.data)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	stop := min(end+1, int64(len(file.data)))

	return io.NopCloser(bytes.NewReader(slices.Clone(file.data[start:stop]))), nil
}

func (d *fullDriver) DeleteMany(ctx context.Context, paths []string) []storage.DeleteFailure {
	d.mu.Lock()
	d.deleteManyCalls++
	d.mu.Unlock()
	var failures []storage.DeleteFailure
	for _, path := range paths {
		if err := d.minimalDriver.Delete(ctx, path); err != nil {
			failures = append(failures, storage.DeleteFailure{Path: path, Err: err})
		}
	}

	return failures
}

func (d *fullDriver) MakeDirectory(_ context.Context, path string) error {
	d.mu.Lock()
	d.makeDirCalls++
	d.mu.Unlock()
	d.backend.mu.Lock()
	d.backend.dirs[d.key(path)] = true
	d.backend.mu.Unlock()

	return nil
}

func (d *fullDriver) DirectoryExists(_ context.Context, path string) (bool, error) {
	d.mu.Lock()
	d.dirExistsCalls++
	d.mu.Unlock()
	d.backend.mu.Lock()
	defer d.backend.mu.Unlock()
	dirKey := d.key(path)
	if d.backend.dirs[dirKey] {
		return true, nil
	}
	for k := range d.backend.files {
		if strings.HasPrefix(k, dirKey+"/") {
			return true, nil
		}
	}

	return false, nil
}

func (d *fullDriver) Copy(_ context.Context, path, destination string) (bool, error) {
	d.mu.Lock()
	d.copyCalls++
	allow := d.allowNativeCopy
	d.mu.Unlock()
	if !allow {
		return false, nil
	}
	d.backend.mu.Lock()
	defer d.backend.mu.Unlock()
	file, ok := d.backend.files[d.key(path)]
	if !ok {
		return false, &fs.PathError{Op: "copy", Path: path, Err: fs.ErrNotExist}
	}
	d.backend.files[d.key(destination)] = memoryFile{
		data:         slices.Clone(file.data),
		contentType:  file.contentType,
		lastModified: file.lastModified,
	}

	return true, nil
}

func (d *fullDriver) Rename(_ context.Context, path, destination string) (bool, error) {
	d.mu.Lock()
	d.renameCalls++
	allow := d.allowNativeMove
	d.mu.Unlock()
	if !allow {
		return false, nil
	}
	d.backend.mu.Lock()
	defer d.backend.mu.Unlock()
	file, ok := d.backend.files[d.key(path)]
	if !ok {
		return false, &fs.PathError{Op: "rename", Path: path, Err: fs.ErrNotExist}
	}
	d.backend.files[d.key(destination)] = file
	delete(d.backend.files, d.key(path))

	return true, nil
}

func (d *fullDriver) URL(_ context.Context, path string) (string, error) {
	return fmt.Sprintf("https://storage.example.com/%s/%s", d.bucket, d.key(path)), nil
}

func (d *fullDriver) TemporaryURL(_ context.Context, path string, lifetime time.Duration, options storage.TemporaryURLOptions) (string, error) {
	d.mu.Lock()
	d.lastTempLifetime = lifetime
	d.lastTempOptions = options
	d.mu.Unlock()

	return fmt.Sprintf("https://signed.example.com/%s/%s?ttl=%d", d.bucket, d.key(path), int(lifetime.Seconds())), nil
}

func (d *fullDriver) TemporaryUploadURL(_ context.Context, path string, lifetime time.Duration, contentType string) (storage.SignedRequest, error) {
	d.mu.Lock()
	d.lastUploadType = contentType
	d.mu.Unlock()
	header := http.Header{}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}

	return storage.SignedRequest{
		URL:    fmt.Sprintf("https://upload.example.com/%s/%s?ttl=%d", d.bucket, d.key(path), int(lifetime.Seconds())),
		Method: http.MethodPut,
		Header: header,
	}, nil
}

func (d *fullDriver) Location(path string) string {
	return fmt.Sprintf("mem://%s/%s", d.bucket, d.key(path))
}

func TestMinimalCustomDriverSupportsCoreOperationsAndFallbacks(t *testing.T) {
	ctx := t.Context()
	backend := newMemoryBackend()
	backend.failDeletes["reports/locked.txt"] = errors.New("permission denied")

	type memSettings struct {
		prefix string
	}
	disk, err := storage.New(
		config.Filesystems{
			Default: "custom",
			Disks: map[string]config.Disk{
				"custom": config.CustomDisk{Driver: "mem", Settings: memSettings{prefix: "app"}},
			},
		},
		t.TempDir(),
		slog.New(slog.DiscardHandler),
		map[string]storage.DriverFactory{
			"mem": func(settings any) (storage.Driver, error) {
				cfg, ok := settings.(memSettings)
				if !ok {
					return nil, fmt.Errorf("unexpected settings %T", settings)
				}

				return &minimalDriver{backend: backend, prefix: cfg.prefix}, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Put, Get, Stat, Exists, Missing, Size, MimeType, LastModified, JSON, Open (fs.FS).
	if err := disk.Put(ctx, "reports/jan.txt", []byte("hello world")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, "reports/2026/feb.txt", []byte("february")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, "settings.json", []byte(`{"theme":"dark"}`)); err != nil {
		t.Fatal(err)
	}

	got, err := disk.Get(ctx, "reports/jan.txt")
	if err != nil || string(got) != "hello world" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if _, err := disk.GetWithLimit(ctx, "reports/jan.txt", 4); !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("GetWithLimit = %v, want ErrTooLarge", err)
	}
	var settings struct {
		Theme string `json:"theme"`
	}
	settings, err = disk.JSON[struct {
		Theme string `json:"theme"`
	}](ctx, "settings.json")
	if err != nil || settings.Theme != "dark" {
		t.Fatalf("JSON = %+v, %v", settings, err)
	}

	if ok, err := disk.Exists(ctx, "reports/jan.txt"); err != nil || !ok {
		t.Fatalf("Exists = %v, %v", ok, err)
	}
	if missing, err := disk.Missing(ctx, "reports/nope.txt"); err != nil || !missing {
		t.Fatalf("Missing = %v, %v", missing, err)
	}
	if size, err := disk.Size(ctx, "reports/jan.txt"); err != nil || size != 11 {
		t.Fatalf("Size = %d, %v", size, err)
	}
	if mime, err := disk.MimeType(ctx, "reports/jan.txt"); err != nil || mime != "text/plain; charset=utf-8" {
		t.Fatalf("MimeType = %q, %v", mime, err)
	}
	if modified, err := disk.LastModified(ctx, "reports/jan.txt"); err != nil || modified.Year() != 2026 {
		t.Fatalf("LastModified = %v, %v", modified, err)
	}

	// fs.FS integration.
	fsData, err := fs.ReadFile(disk, "reports/jan.txt")
	if err != nil || string(fsData) != "hello world" {
		t.Fatalf("fs.ReadFile = %q, %v", fsData, err)
	}

	// Invalid paths are rejected before reaching the driver.
	if _, err := disk.Get(ctx, "../secret"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("traversal Get = %v, want fs.ErrInvalid", err)
	}

	// Listings: Files, AllFiles, Directories, AllDirectories.
	if files := collect(t, disk.Files(ctx, "reports")); !slices.Equal(files, []string{"reports/jan.txt"}) {
		t.Fatalf("Files = %v", files)
	}
	if files := collect(t, disk.AllFiles(ctx, "reports")); !slices.Equal(files, []string{"reports/2026/feb.txt", "reports/jan.txt"}) {
		t.Fatalf("AllFiles = %v", files)
	}
	if dirs := collect(t, disk.Directories(ctx, "reports")); !slices.Equal(dirs, []string{"reports/2026"}) {
		t.Fatalf("Directories = %v", dirs)
	}
	if dirs := collect(t, disk.AllDirectories(ctx, "")); !slices.Equal(dirs, []string{"reports", "reports/2026"}) {
		t.Fatalf("AllDirectories = %v", dirs)
	}

	// Default MakeDirectory (no-op) and DirectoryExists (derived from List).
	if err := disk.MakeDirectory(ctx, "empty"); err != nil {
		t.Fatalf("MakeDirectory = %v", err)
	}
	if exists, err := disk.DirectoryExists(ctx, "reports"); err != nil || !exists {
		t.Fatalf("DirectoryExists(reports) = %v, %v", exists, err)
	}
	if exists, err := disk.DirectoryExists(ctx, "absent"); err != nil || exists {
		t.Fatalf("DirectoryExists(absent) = %v, %v", exists, err)
	}

	// Seeking fallback without RangeReader (forward skip, backward reopen, past EOF).
	file, err := disk.ReadStream(ctx, "reports/jan.txt")
	if err != nil {
		t.Fatal(err)
	}
	if pos, err := file.Seek(0, io.SeekEnd); err != nil || pos != 11 {
		t.Fatalf("SeekEnd = %d, %v", pos, err)
	}
	if pos, err := file.Seek(6, io.SeekStart); err != nil || pos != 6 {
		t.Fatalf("SeekStart(6) = %d, %v", pos, err)
	}
	tail, err := io.ReadAll(file)
	if err != nil || string(tail) != "world" {
		t.Fatalf("Read after forward seek = %q, %v", tail, err)
	}
	if pos, err := file.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("SeekStart(0) = %d, %v", pos, err)
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(file, head); err != nil || string(head) != "hello" {
		t.Fatalf("Read after backward seek = %q, %v", head, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	// Copy and Move streaming fallbacks, plus self-transfer rejection.
	if err := disk.Copy(ctx, "reports/jan.txt", "reports/jan.txt"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("self Copy = %v, want fs.ErrInvalid", err)
	}
	if err := disk.Copy(ctx, "reports/jan.txt", "archive/jan.txt"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Move(ctx, "archive/jan.txt", "archive/moved.txt"); err != nil {
		t.Fatal(err)
	}
	if exists, _ := disk.Exists(ctx, "archive/jan.txt"); exists {
		t.Fatal("Move left source file behind")
	}
	if got, err := disk.Get(ctx, "archive/moved.txt"); err != nil || string(got) != "hello world" {
		t.Fatalf("moved contents = %q, %v", got, err)
	}

	// DeleteMany sequential fallback collects partial failures and deletes the rest.
	if err := disk.Put(ctx, "reports/locked.txt", []byte("stay")); err != nil {
		t.Fatal(err)
	}
	err = disk.DeleteMany(ctx, []string{"reports/jan.txt", "reports/locked.txt"})
	delErr, ok := errors.AsType[*storage.DeleteError](err)
	if !ok || len(delErr.Failures) != 1 || delErr.Failures[0].Path != "reports/locked.txt" {
		t.Fatalf("DeleteMany = %v, want 1 failure for reports/locked.txt", err)
	}
	if exists, _ := disk.Exists(ctx, "reports/jan.txt"); exists {
		t.Fatal("DeleteMany did not delete reports/jan.txt")
	}
	if exists, _ := disk.Exists(ctx, "reports/locked.txt"); !exists {
		t.Fatal("DeleteMany deleted failed path")
	}

	// DeleteDirectory removes nested entries.
	if err := disk.DeleteDirectory(ctx, "reports"); err != nil {
		t.Fatal(err)
	}
	if files := collect(t, disk.AllFiles(ctx, "reports")); len(files) != 0 {
		t.Fatalf("reports still has %v after DeleteDirectory", files)
	}

	// Unsupported capabilities return errors.ErrUnsupported.
	if _, err := disk.Path(ctx, "settings.json"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Path = %v, want ErrUnsupported", err)
	}
	if _, err := disk.URL(ctx, "settings.json"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("URL = %v, want ErrUnsupported", err)
	}
	if _, err := disk.TemporaryURL(ctx, "settings.json", time.Minute); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("TemporaryURL = %v, want ErrUnsupported", err)
	}
	if _, err := disk.TemporaryUploadURL(ctx, "settings.json", time.Minute); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("TemporaryUploadURL = %v, want ErrUnsupported", err)
	}
}

func TestCustomDriverOptionalInterfacesAndCrossDiskAliases(t *testing.T) {
	ctx := t.Context()
	shared := newMemoryBackend()
	other := newMemoryBackend()

	primary := &fullDriver{
		minimalDriver:   &minimalDriver{backend: shared, prefix: "shared"},
		bucket:          "acme",
		allowNativeCopy: true,
		allowNativeMove: true,
	}
	alias := &fullDriver{
		minimalDriver: &minimalDriver{backend: shared, prefix: "shared"},
		bucket:        "acme",
	}
	distinct := &fullDriver{
		minimalDriver: &minimalDriver{backend: other, prefix: "other"},
		bucket:        "backups",
	}

	instances := map[string]storage.Driver{
		"primary":  primary,
		"alias":    alias,
		"distinct": distinct,
	}
	disk, err := storage.New(
		config.Filesystems{
			Default: "primary",
			Disks: map[string]config.Disk{
				"primary":  config.CustomDisk{Driver: "full", Settings: "primary"},
				"alias":    config.CustomDisk{Driver: "full", Settings: "alias"},
				"distinct": config.CustomDisk{Driver: "full", Settings: "distinct"},
			},
		},
		t.TempDir(),
		slog.New(slog.DiscardHandler),
		map[string]storage.DriverFactory{
			"full": func(settings any) (storage.Driver, error) {
				return instances[settings.(string)], nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := disk.Put(ctx, "doc.txt", []byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}

	// RangeReader is invoked when seeking past offset 0.
	file, err := disk.ReadStream(ctx, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(10, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(got) != "abcdef" {
		t.Fatalf("RangeReader read = %q, %v", got, err)
	}
	if !slices.Equal(primary.openRanges, [][2]int64{{10, 15}}) {
		t.Fatalf("openRanges = %v, want [[10 15]]", primary.openRanges)
	}

	// Native Copier and Renamer (Move does not call Delete when Rename succeeds).
	if err := disk.Copy(ctx, "doc.txt", "copy.txt"); err != nil {
		t.Fatal(err)
	}
	if primary.copyCalls != 1 {
		t.Fatalf("copyCalls = %d, want 1", primary.copyCalls)
	}
	if err := disk.Move(ctx, "copy.txt", "moved.txt"); err != nil {
		t.Fatal(err)
	}
	if primary.renameCalls != 1 || primary.deleteCalls != 0 {
		t.Fatalf("renameCalls=%d deleteCalls=%d, want 1 and 0", primary.renameCalls, primary.deleteCalls)
	}

	// Returning false from Rename falls back to Copy + Delete; returning false from Copy streams.
	primary.allowNativeMove = false
	if err := disk.Move(ctx, "moved.txt", "copied-then-deleted.txt"); err != nil {
		t.Fatal(err)
	}
	if primary.renameCalls != 2 || primary.copyCalls != 2 || primary.deleteCalls != 1 {
		t.Fatalf("after rename fallback: rename=%d copy=%d delete=%d", primary.renameCalls, primary.copyCalls, primary.deleteCalls)
	}
	primary.allowNativeCopy = false
	if err := disk.Copy(ctx, "copied-then-deleted.txt", "streamed.txt"); err != nil {
		t.Fatal(err)
	}
	if data, err := disk.Get(ctx, "streamed.txt"); err != nil || string(data) != "0123456789abcdef" {
		t.Fatalf("streamed copy = %q, %v", data, err)
	}

	// DirectoryMaker & DirectoryChecker.
	if err := disk.MakeDirectory(ctx, "empty-dir"); err != nil {
		t.Fatal(err)
	}
	if exists, err := disk.DirectoryExists(ctx, "empty-dir"); err != nil || !exists {
		t.Fatalf("DirectoryExists(empty-dir) = %v, %v", exists, err)
	}
	if primary.makeDirCalls != 1 || primary.dirExistsCalls != 1 {
		t.Fatalf("makeDirCalls=%d dirExistsCalls=%d, want 1 and 1", primary.makeDirCalls, primary.dirExistsCalls)
	}

	// BatchDeleter.
	if err := disk.DeleteMany(ctx, []string{"copied-then-deleted.txt", "streamed.txt"}); err != nil {
		t.Fatal(err)
	}
	if primary.deleteManyCalls != 1 {
		t.Fatalf("deleteManyCalls = %d, want 1", primary.deleteManyCalls)
	}

	// URLGenerator, TemporaryURLGenerator, TemporaryUploadURLGenerator.
	link, err := disk.URL(ctx, "doc.txt")
	if err != nil || link != "https://storage.example.com/acme/shared/doc.txt" {
		t.Fatalf("URL = %q, %v", link, err)
	}
	tempLink, err := disk.TemporaryURL(ctx, "doc.txt", 5*time.Minute, storage.DownloadAs("Doc.txt"), storage.ContentType("text/plain"))
	if err != nil || tempLink != "https://signed.example.com/acme/shared/doc.txt?ttl=300" {
		t.Fatalf("TemporaryURL = %q, %v", tempLink, err)
	}
	if primary.lastTempLifetime != 5*time.Minute || !strings.Contains(primary.lastTempOptions.ContentDisposition, "attachment") || primary.lastTempOptions.ContentType != "text/plain" {
		t.Fatalf("TemporaryURL options = %+v (ttl %v)", primary.lastTempOptions, primary.lastTempLifetime)
	}
	upload, err := disk.TemporaryUploadURLWithType(ctx, "incoming/video.mp4", 2*time.Minute, "video/mp4")
	if err != nil || upload.Method != http.MethodPut || upload.Header.Get("Content-Type") != "video/mp4" || primary.lastUploadType != "video/mp4" {
		t.Fatalf("TemporaryUploadURLWithType = %+v, %v (lastType=%q)", upload, err, primary.lastUploadType)
	}

	// Locator prevents moving/copying onto an aliased disk while distinct disks succeed.
	if err := disk.MoveToDisk(ctx, "doc.txt", disk.Disk("alias"), ""); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("MoveToDisk onto alias = %v, want fs.ErrInvalid", err)
	}
	if exists, _ := disk.Exists(ctx, "doc.txt"); !exists {
		t.Fatal("MoveToDisk onto alias deleted source file")
	}
	if err := disk.MoveToDisk(ctx, "doc.txt", disk.Disk("distinct"), "archived/doc.txt"); err != nil {
		t.Fatal(err)
	}
	if exists, _ := disk.Exists(ctx, "doc.txt"); exists {
		t.Fatal("MoveToDisk to distinct disk left source behind")
	}
	if data, err := disk.Disk("distinct").Get(ctx, "archived/doc.txt"); err != nil || string(data) != "0123456789abcdef" {
		t.Fatalf("distinct disk contents = %q, %v", data, err)
	}

	// On-demand Build uses registered drivers and supports URLs.
	built, err := disk.Build(config.CustomDisk{Driver: "full", Settings: "distinct"})
	if err != nil {
		t.Fatal(err)
	}
	builtURL, err := built.URL(ctx, "archived/doc.txt")
	if err != nil || builtURL != "https://storage.example.com/backups/other/archived/doc.txt" {
		t.Fatalf("built.URL = %q, %v", builtURL, err)
	}
}

func TestReadThroughWithCustomDisks(t *testing.T) {
	ctx := t.Context()
	primaryDriver := &fullDriver{
		minimalDriver: &minimalDriver{backend: newMemoryBackend()},
		bucket:        "new-bucket",
	}
	fallbackDriver := &fullDriver{
		minimalDriver: &minimalDriver{backend: newMemoryBackend()},
		bucket:        "old-bucket",
	}

	disk, err := storage.New(
		config.Filesystems{
			Default: "through",
			Disks: map[string]config.Disk{
				"primary":  config.CustomDisk{Driver: "mem", Settings: primaryDriver},
				"fallback": config.CustomDisk{Driver: "mem", Settings: fallbackDriver},
				"through":  config.ReadThroughDisk{Primary: "primary", Fallback: "fallback"},
			},
		},
		t.TempDir(),
		slog.New(slog.DiscardHandler),
		map[string]storage.DriverFactory{
			"mem": func(settings any) (storage.Driver, error) {
				return settings.(storage.Driver), nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := disk.Disk("fallback").Put(ctx, "legacy.txt", []byte("from fallback")); err != nil {
		t.Fatal(err)
	}

	// Before promotion, URL resolves from fallback while TemporaryUploadURL targets primary.
	if link, err := disk.URL(ctx, "legacy.txt"); err != nil || !strings.Contains(link, "old-bucket") {
		t.Fatalf("URL before promotion = %q, %v", link, err)
	}
	if upload, err := disk.TemporaryUploadURL(ctx, "fresh.txt", time.Minute); err != nil || !strings.Contains(upload.URL, "new-bucket") {
		t.Fatalf("TemporaryUploadURL = %+v, %v", upload, err)
	}

	// Reading promotes to primary.
	if data, err := disk.Get(ctx, "legacy.txt"); err != nil || string(data) != "from fallback" {
		t.Fatalf("Get = %q, %v", data, err)
	}
	if link, err := disk.URL(ctx, "legacy.txt"); err != nil || !strings.Contains(link, "new-bucket") {
		t.Fatalf("URL after promotion = %q, %v", link, err)
	}

	// Moving on a read-through disk deletes from both primary and fallback.
	if err := disk.Move(ctx, "legacy.txt", "migrated.txt"); err != nil {
		t.Fatal(err)
	}
	if exists, _ := disk.Disk("fallback").Exists(ctx, "legacy.txt"); exists {
		t.Fatal("Move on read-through disk left copy on fallback")
	}
	if exists, _ := disk.Disk("primary").Exists(ctx, "migrated.txt"); !exists {
		t.Fatal("Move on read-through disk did not write migrated.txt to primary")
	}
}

func TestCustomDriverConfigurationAndReaderErrors(t *testing.T) {
	ctx := t.Context()

	_, err := storage.New(
		config.Filesystems{
			Default: "a",
			Disks: map[string]config.Disk{
				"a": config.CustomDisk{},
				"b": config.CustomDisk{Driver: "missing"},
				"c": config.CustomDisk{Driver: "failing"},
				"d": config.CustomDisk{Driver: "nildriver"},
			},
		},
		t.TempDir(),
		nil,
		map[string]storage.DriverFactory{
			"failing": func(any) (storage.Driver, error) {
				return nil, errors.New("bad credentials")
			},
			"nildriver": func(any) (storage.Driver, error) {
				return nil, nil
			},
		},
	)
	for _, want := range []string{
		"the a disk: a custom disk needs a Driver name",
		`the b disk: there's no storage driver named "missing"`,
		"the c disk: bad credentials",
		"the d disk: the nildriver storage driver returned a nil Driver",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New error = %v, want substring %q", err, want)
		}
	}

	// Nil reader and unknown-size seek errors.
	backend := newMemoryBackend()
	disk, err := storage.New(
		config.Filesystems{
			Default: "nilread",
			Disks: map[string]config.Disk{
				"nilread": config.CustomDisk{Driver: "nilread"},
				"unknown": config.CustomDisk{Driver: "unknown"},
			},
		},
		t.TempDir(),
		nil,
		map[string]storage.DriverFactory{
			"nilread": func(any) (storage.Driver, error) {
				return &minimalDriver{backend: backend, returnNilReader: true}, nil
			},
			"unknown": func(any) (storage.Driver, error) {
				return &minimalDriver{backend: backend, unknownSize: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := disk.ReadStream(ctx, "any.txt"); err == nil || !strings.Contains(err.Error(), "nil reader") {
		t.Fatalf("nil reader ReadStream = %v", err)
	}
	if err := disk.Disk("unknown").Put(ctx, "stream.txt", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	f, err := disk.Disk("unknown").ReadStream(ctx, "stream.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(0, io.SeekEnd); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Seek on unknown-size file = %v, want ErrUnsupported", err)
	}
}
