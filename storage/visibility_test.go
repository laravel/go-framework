package storage_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/storage"
)

type application struct{ disk *storage.Disk }

func (a application) Storage() *storage.Disk { return a.disk }

func aclRecordingS3(t *testing.T) (*sync.Map, string) {
	t.Helper()
	var acls sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			acls.Store(r.URL.Path, r.Header.Get("X-Amz-Acl"))
			_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>upload</UploadId></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPut && query.Has("partNumber"):
			if r.Header.Get("X-Amz-Acl") != "" {
				http.Error(w, "<Error><Code>InvalidArgument</Code></Error>", http.StatusBadRequest)
				return
			}
			w.Header().Set("ETag", "\"part\"")
		case r.Method == http.MethodPost && query.Has("uploadId"):
			_, _ = io.WriteString(w, "<CompleteMultipartUploadResult></CompleteMultipartUploadResult>")
		case r.Method == http.MethodPut:
			acls.Store(r.URL.Path, r.Header.Get("X-Amz-Acl"))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)

	return &acls, server.URL
}

func TestS3WritesGiveObjectsTheirVisibility(t *testing.T) {
	acls, endpoint := aclRecordingS3(t)
	disk, err := storage.New(config.Filesystems{Default: "s3", Disks: map[string]config.Disk{"s3": config.S3Disk{
		Bucket:      "acme",
		Region:      "us-east-1",
		Endpoint:    endpoint,
		PathStyle:   true,
		Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"},
	}}}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	must(t, disk.Put(ctx, "default.txt", []byte("bucket default")))
	must(t, disk.WithVisibility(storage.Public).Put(ctx, "public.txt", []byte("for everyone")))
	must(t, disk.WithVisibility(storage.Private).Put(ctx, "private.txt", []byte("for the owner")))
	must(t, storage.Use("s3").WithVisibility(storage.Public).Put(scope.With(ctx, application{disk}), "lazy.txt", []byte("named later")))
	must(t, disk.WithVisibility(storage.Public).WriteStream(ctx, "large.bin", bytes.NewReader(make([]byte, 8<<20+1))))

	for path, want := range map[string]string{
		"/acme/default.txt": "",
		"/acme/public.txt":  "public-read",
		"/acme/private.txt": "private",
		"/acme/lazy.txt":    "public-read",
		"/acme/large.bin":   "public-read",
	} {
		if got, ok := acls.Load(path); !ok || got != want {
			t.Errorf("x-amz-acl for %s = %q (sent: %v), want %q", path, got, ok, want)
		}
	}

	if err := disk.WithVisibility("everyone").Put(ctx, "odd.txt", nil); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("Put with an unknown visibility = %v, want an error matching fs.ErrInvalid", err)
	}
	if _, sent := acls.Load("/acme/odd.txt"); sent {
		t.Error("Put with an unknown visibility still wrote the object")
	}
}

func TestCloudBucketsLeaveACLsToTheBucket(t *testing.T) {
	acls, endpoint := aclRecordingS3(t)
	disk, err := storage.New(config.Filesystems{Default: "cloud", Disks: map[string]config.Disk{"cloud": config.CloudDisk{
		Bucket:      "acme",
		Endpoint:    endpoint,
		Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"},
	}}}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	must(t, disk.WithVisibility(storage.Public).Put(t.Context(), "avatar.png", []byte("png")))

	if got, ok := acls.Load("/acme/avatar.png"); !ok || got != "" {
		t.Errorf("x-amz-acl for a Laravel Cloud bucket = %q (sent: %v), want none", got, ok)
	}
}

func TestLocalWritesGiveFilesTheirVisibility(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix file modes")
	}
	root := t.TempDir()
	disk, err := storage.New(config.Filesystems{Default: "private", Disks: map[string]config.Disk{
		"private": config.LocalDisk{Root: filepath.Join(root, "private")},
		"public":  config.LocalDisk{Root: filepath.Join(root, "public"), Public: true},
	}}, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	must(t, disk.WithVisibility(storage.Public).Put(ctx, "shared.txt", []byte("shared")))
	must(t, disk.Disk("public").WithVisibility(storage.Private).Put(ctx, "secret.txt", []byte("secret")))
	must(t, disk.Disk("public").Put(ctx, "default.txt", []byte("default")))

	for path, want := range map[string]fs.FileMode{
		"private/shared.txt": 0o644,
		"public/secret.txt":  0o600,
		"public/default.txt": 0o644,
	} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode of %s = %o, want %o", path, got, want)
		}
	}
}
