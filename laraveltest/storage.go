package laraveltest

import (
	"context"
	"maps"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"
)

// FakeDisk replaces each named filesystem disk with a temporary local
// directory created by t.TempDir, so tests never read or modify real local or
// S3 storage. When no names are given, FakeDisk replaces the default disk from
// FILESYSTEM_DISK:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.FakeDisk("public"))
//
// Faked local disks keep their original mount path and visibility. Faked S3
// and custom disks become public and serve files at /<name>. Faked Laravel
// Cloud buckets also mount at /<name>, with private buckets serving files only
// through temporary URLs. FakeDisk replaces the disks after
// [laravel.Options.Configure] runs, so it fakes disks that Configure adds, and
// it fails the test if any named disk does not exist in the final
// config.Filesystems.Disks.
func FakeDisk(names ...string) Option {
	return OptionFunc(func(t testing.TB, options *laravel.Options) {
		t.Helper()

		configureLast(options, func(cfg *config.Config) {
			t.Helper()

			cfg.Filesystems.Disks = maps.Clone(cfg.Filesystems.Disks)
			names := names
			if len(names) == 0 {
				names = []string{cfg.Filesystems.Default}
			}
			for _, name := range names {
				disk, ok := cfg.Filesystems.Disks[name]
				if !ok {
					t.Fatalf("laraveltest: there's no disk named %s to fake in config.Filesystems.Disks", name)
				}
				fake := config.LocalDisk{Root: t.TempDir()}
				switch disk := disk.(type) {
				case config.LocalDisk:
					fake.Mount, fake.Public = disk.Mount, disk.Public
				case config.S3Disk, config.CustomDisk:
					fake.Mount, fake.Public = "/"+name, true
				case config.CloudDisk:
					fake.Mount, fake.Public = "/"+name, disk.URL != ""
				}
				cfg.Filesystems.Disks[name] = fake
			}
		})
	})
}

// Disk returns the application's storage disk named name wrapped in a [*Disk]
// with test assertions:
//
//	client.Disk("public").AssertExists("avatars/1.png")
func (c *Client) Disk(name string) *Disk {
	return &Disk{Disk: storage.From(c.Context()).Disk(name), t: c.t}
}

// Disk wraps a [*storage.Disk] with test assertion helpers. Obtain one from
// [Client.Disk]. Assertion methods report failures on the test and return d
// for chaining.
type Disk struct {
	*storage.Disk

	t testing.TB
}

// AssertExists fails the test unless a file exists at path on d, and returns d
// for chaining.
func (d *Disk) AssertExists(path string) *Disk {
	d.t.Helper()

	if exists, err := d.Exists(context.Background(), path); err != nil || !exists {
		d.t.Errorf("expected the file %s to exist on the disk, but it doesn't%s", path, because(err))
	}

	return d
}

// AssertMissing fails the test if a file exists at path on d, and returns d
// for chaining.
func (d *Disk) AssertMissing(path string) *Disk {
	d.t.Helper()

	if exists, err := d.Exists(context.Background(), path); err != nil || exists {
		d.t.Errorf("expected no file at %s on the disk, but there is one%s", path, because(err))
	}

	return d
}

// AssertContents fails the test unless the file at path can be read and its
// contents equal want, and returns d for chaining.
func (d *Disk) AssertContents(path, want string) *Disk {
	d.t.Helper()

	got, err := d.Get(context.Background(), path)
	if err != nil {
		d.t.Errorf("expected the file %s to hold %q, but it can't be read: %v", path, want, err)
	} else if string(got) != want {
		d.t.Errorf("expected the file %s to hold %q, but it holds %q", path, want, got)
	}

	return d
}

func because(err error) string {
	if err == nil {
		return ""
	}

	return ": " + err.Error()
}
