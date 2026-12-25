package storage

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"os"
	"slices"

	"go.laravel.com/config"
)

// readThrough reads from its primary, or from its fallback when the
// primary doesn't have the file. Writes and listings use the primary.
type readThrough struct {
	primary   driver
	fallback  driver
	promotion config.Promotion
	logger    *slog.Logger
}

// open reads a file the primary doesn't have from the fallback, and copies
// it to the primary as the promotion says. The copy is spooled to a
// temporary file, which the returned file reads from.
func (t *readThrough) open(ctx context.Context, path string) (*File, error) {
	if file, err := t.primary.open(ctx, path); !errors.Is(err, fs.ErrNotExist) {
		return file, err
	}
	file, err := t.fallback.open(ctx, path)
	if err != nil || t.promotion == config.PromoteNever {
		return file, err
	}
	defer file.Close()

	spool, err := os.CreateTemp("", "laravel-storage-*")
	if err != nil {
		return nil, err
	}
	spooled := &spooledFile{File: spool}
	if promoted, err := t.promote(ctx, path, file, spool); promoted != nil || err != nil {
		spooled.Close()
		return promoted, err
	}

	return &File{Metadata: file.Metadata, path: path, content: spooled}, nil
}

// promote copies file to the primary through spool, and leaves spool at
// its start to be read. It returns the primary's file instead when another
// request promoted the file while this one read it.
func (t *readThrough) promote(ctx context.Context, path string, file *File, spool *os.File) (*File, error) {
	if _, err := io.Copy(spool, file); err != nil {
		return nil, err
	}
	if promoted, err := t.primary.open(ctx, path); !errors.Is(err, fs.ErrNotExist) {
		return promoted, err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := t.primary.write(ctx, path, spool); err != nil {
		if t.promotion == config.PromoteRequired {
			return nil, err
		}
		cmp.Or(t.logger, slog.Default()).ErrorContext(ctx, "copying a file to a read-through disk's primary failed", "path", path, "error", err)
	}
	_, err := spool.Seek(0, io.SeekStart)

	return nil, err
}

// A spooledFile is a temporary file, removed once it's closed.
type spooledFile struct {
	*os.File
}

func (f *spooledFile) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}

func (t *readThrough) stat(ctx context.Context, path string) (Metadata, error) {
	if metadata, err := t.primary.stat(ctx, path); !errors.Is(err, fs.ErrNotExist) {
		return metadata, err
	}

	return t.fallback.stat(ctx, path)
}

func (t *readThrough) write(ctx context.Context, path string, r io.Reader) error {
	return t.primary.write(ctx, path, r)
}

// delete removes the file from both disks, so an old copy can't come back
// from the fallback.
func (t *readThrough) delete(ctx context.Context, path string) error {
	if err := t.fallback.delete(ctx, path); err != nil {
		return err
	}

	return t.primary.delete(ctx, path)
}

// deleteMany keeps the primary's copy of a file that the fallback couldn't
// delete, as delete does.
func (t *readThrough) deleteMany(ctx context.Context, paths []string) []DeleteFailure {
	failures := t.fallback.deleteMany(ctx, paths)
	kept := make(map[string]bool, len(failures))
	for _, failure := range failures {
		kept[failure.Path] = true
	}
	deleted := slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return kept[path] })

	return append(failures, t.primary.deleteMany(ctx, deleted)...)
}

func (t *readThrough) list(ctx context.Context, directory string, recursive, directories bool) iter.Seq2[string, error] {
	return t.primary.list(ctx, directory, recursive, directories)
}

func (t *readThrough) makeDirectory(ctx context.Context, path string) error {
	return t.primary.makeDirectory(ctx, path)
}

func (t *readThrough) directoryExists(ctx context.Context, path string) (bool, error) {
	if exists, err := t.primary.directoryExists(ctx, path); exists || err != nil {
		return exists, err
	}

	return t.fallback.directoryExists(ctx, path)
}

func (t *readThrough) deleteDirectory(ctx context.Context, path string) error {
	if err := t.fallback.deleteDirectory(ctx, path); err != nil {
		return err
	}

	return t.primary.deleteDirectory(ctx, path)
}
