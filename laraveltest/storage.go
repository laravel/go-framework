package laraveltest

import (
	"context"
	"maps"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"
)

// FakeDisk replaces each named disk with an empty directory that lasts as
// long as the test, even a disk that keeps its files in S3, so the test
// never touches real files. Without names, it replaces the default disk,
// the one FILESYSTEM_DISK names:
//
//	client := laraveltest.New(t, bootstrap.Options(), laraveltest.FakeDisk("public"))
//
// A faked local disk keeps its mount, so its URLs work as before. A faked
// S3 disk is public, and serves its files at /<name>. A faked Laravel Cloud
// bucket also serves its files at /<name>, and a private bucket's files
// only through temporary URLs.
func FakeDisk(names ...string) Option {
	return OptionFunc(func(t testing.TB, options *laravel.Options) {
		t.Helper()

		cfg := *options.Config
		cfg.Filesystems.Disks = maps.Clone(cfg.Filesystems.Disks)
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
			case config.S3Disk:
				fake.Mount, fake.Public = "/"+name, true
			case config.CloudDisk:
				fake.Mount, fake.Public = "/"+name, disk.URL != ""
			}
			cfg.Filesystems.Disks[name] = fake
		}
		options.Config = &cfg
	})
}

// Disk returns the application's disk named name, with assertions about
// its files:
//
//	client.Disk("public").AssertExists("avatars/1.png")
func (c *Client) Disk(name string) *Disk {
	return &Disk{Disk: storage.From(c.Context()).Disk(name), t: c.t}
}

// A Disk is one of the application's disks in a test.
type Disk struct {
	*storage.Disk

	t testing.TB
}

// AssertExists asserts that there's a file at path.
func (d *Disk) AssertExists(path string) *Disk {
	d.t.Helper()

	if exists, err := d.Exists(context.Background(), path); err != nil || !exists {
		d.t.Errorf("expected the file %s to exist on the disk, but it doesn't%s", path, because(err))
	}

	return d
}

// AssertMissing asserts that there's no file at path.
func (d *Disk) AssertMissing(path string) *Disk {
	d.t.Helper()

	if exists, err := d.Exists(context.Background(), path); err != nil || exists {
		d.t.Errorf("expected no file at %s on the disk, but there is one%s", path, because(err))
	}

	return d
}

// AssertContents asserts that the file at path holds exactly want.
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
