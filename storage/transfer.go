package storage

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
)

// Copy copies the file at path to destination on the same disk, replacing any
// existing file at destination. It returns an error matching [fs.ErrInvalid] if
// path and destination refer to the same file.
func (d *Disk) Copy(ctx context.Context, path, destination string) error {
	d = d.in(ctx)
	return transfer(ctx, d.driver, path, d.driver, destination, false)
}

// Move moves the file at path to destination on the same disk, replacing any
// existing file at destination. On a local disk, Move renames the file in
// place. It returns an error matching [fs.ErrInvalid] if path and destination
// refer to the same file.
func (d *Disk) Move(ctx context.Context, path, destination string) error {
	d = d.in(ctx)
	return transfer(ctx, d.driver, path, d.driver, destination, true)
}

// CopyToDisk copies the file at path to disk to, storing it at as (or at path
// when as is empty). Between two S3 disks on the same service and region,
// files up to 5 GiB are copied server-side without streaming bytes through the
// application:
//
//	err := local.CopyToDisk(ctx, "reports/annual.pdf", s3, "")
func (d *Disk) CopyToDisk(ctx context.Context, path string, to *Disk, as string) error {
	d = d.in(ctx)
	to = to.in(ctx)
	return transfer(ctx, d.driver, path, to.driver, cmp.Or(as, path), false)
}

// MoveToDisk moves the file at path to disk to, storing it at as (or at path
// when as is empty). It copies the file first and deletes the original only
// after the copy succeeds.
func (d *Disk) MoveToDisk(ctx context.Context, path string, to *Disk, as string) error {
	d = d.in(ctx)
	to = to.in(ctx)
	return transfer(ctx, d.driver, path, to.driver, cmp.Or(as, path), true)
}

// transfer copies path on source to destination on target, inside S3 or
// by renaming when it can, and by streaming the file otherwise. A move
// then deletes the original. A read-through source reads the file from
// whichever disk has it, without promoting it, and a move deletes it from
// both.
func transfer(ctx context.Context, source driver, path string, target driver, destination string, move bool) error {
	path, err := clean("copy", path, false)
	if err != nil {
		return err
	}
	destination, err = clean("copy", destination, false)
	if err != nil {
		return err
	}

	from, err := storeOf(ctx, source, path)
	if err != nil {
		return err
	}
	to := writeStore(target)
	checked := []driver{from}
	if move {
		checked = leaves(source)
	}
	for _, store := range checked {
		if sameObject(store, path, to, destination) {
			return &fs.PathError{Op: "copy", Path: destination, Err: fmt.Errorf("%w: a file can't be copied or moved onto itself", fs.ErrInvalid)}
		}
	}

	if move {
		if _, through := source.(*readThrough); !through {
			renamed, err := renameTransfer(ctx, from, path, to, destination)
			if err != nil {
				return err
			}
			if renamed {
				return nil
			}
		}
	}

	copied, err := copyTransfer(ctx, from, path, to, destination)
	if err != nil {
		return err
	}
	if !copied {
		file, err := from.open(ctx, path)
		if err != nil {
			return err
		}
		err = to.write(ctx, destination, file)
		file.Close()
		if err != nil {
			return err
		}
	}
	if move {
		return source.delete(ctx, path)
	}

	return nil
}

// renameTransfer renames on one local disk or through a custom [Renamer], and
// reports whether it could.
func renameTransfer(ctx context.Context, from driver, path string, to driver, destination string) (bool, error) {
	switch from := from.(type) {
	case *local:
		if to, ok := to.(*local); ok && from.sameRoot(to) {
			return true, from.rename(path, destination)
		}
	case *custom:
		if to, ok := to.(*custom); ok && from == to {
			if renamer, ok := from.driver.(Renamer); ok {
				return renamer.Rename(ctx, path, destination)
			}
		}
	}

	return false, nil
}

// copyTransfer copies inside S3 or through a custom [Copier], and reports
// whether it could.
func copyTransfer(ctx context.Context, from driver, path string, to driver, destination string) (bool, error) {
	switch from := from.(type) {
	case *s3:
		if to, ok := to.(*s3); ok {
			return to.copyFrom(ctx, from, path, destination)
		}
	case *custom:
		if to, ok := to.(*custom); ok && from == to {
			if copier, ok := from.driver.(Copier); ok {
				return copier.Copy(ctx, path, destination)
			}
		}
	}

	return false, nil
}

// leaves returns the local, S3, and custom disks that d keeps files on.
func leaves(d driver) []driver {
	if through, ok := d.(*readThrough); ok {
		return append(leaves(through.primary), leaves(through.fallback)...)
	}

	return []driver{d}
}

// sameObject reports whether path on a and destination on b are one file.
func sameObject(a driver, path string, b driver, destination string) bool {
	switch a := a.(type) {
	case *local:
		if b, ok := b.(*local); ok {
			return path == destination && a.sameRoot(b) || a.sameFile(path, b, destination)
		}
	case *s3:
		if b, ok := b.(*s3); ok {
			return path == destination && a.endpoint == b.endpoint && a.bucket == b.bucket
		}
	case *custom:
		if b, ok := b.(*custom); ok {
			if a == b && path == destination {
				return true
			}
			if locA, ok := a.driver.(Locator); ok {
				if locB, ok := b.driver.(Locator); ok {
					idA, idB := locA.Location(path), locB.Location(destination)
					return idA != "" && idA == idB
				}
			}
		}
	}

	return false
}
