package web

import (
	"context"
	"crypto/rand"
	"os"
	"strings"

	"github.com/gabriel-vasile/mimetype"

	"go.laravel.com/httpclient"
	"go.laravel.com/storage"
)

// Upload represents a file uploaded in a multipart HTTP request. Laravel
// stores the upload in a temporary file until the response finishes, so copy
// or store it with [Upload.Store] or [Upload.StoreAs] before returning.
type Upload struct {
	// Name is the base filename supplied by the client, stripped of any
	// directory path. Treat Name as untrusted input and never use it directly
	// as a filesystem path.
	Name string
	// Size is the uploaded file's size in bytes.
	Size int64

	path string
}

// Open opens the temporary upload file for reading.
func (u *Upload) Open() (*os.File, error) {
	return os.Open(u.path)
}

// Path returns the temporary filesystem path where the uploaded file lives
// until the request completes.
func (u *Upload) Path() string {
	return u.path
}

// ContentType detects and returns the file's MIME type (such as "image/png")
// by inspecting its bytes, ignoring the client-supplied Content-Type header.
func (u *Upload) ContentType() string {
	contentType, _, _ := strings.Cut(u.detect().String(), ";")

	return contentType
}

// Extension returns the file extension matching the detected file bytes (such
// as "png"), or "" if the file type is unknown.
func (u *Upload) Extension() string {
	return strings.TrimPrefix(u.detect().Extension(), ".")
}

func (u *Upload) detect() *mimetype.MIME {
	detected, err := mimetype.DetectFile(u.path)
	if err != nil {
		return mimetype.Lookup("application/octet-stream")
	}

	return detected
}

// Attachment builds an [httpclient.Attachment] for forwarding the uploaded
// file in an outgoing HTTP request using its original filename and detected
// MIME type:
//
//	res, err := httpclient.Attach("photo", form.Photo.Attachment()).Post(r, "https://storage.example.com/photos")
//
// Send the outgoing request before the current handler returns, because the
// temporary file is deleted once the response finishes.
func (u *Upload) Attachment() httpclient.Attachment {
	return httpclient.AttachFile(u.path).As(u.Name).WithMime(u.ContentType())
}

// Store writes the uploaded file to disk under directory using a random
// 40-character filename with [Upload.Extension], and returns its path on disk:
//
//	path, err := form.Avatar.Store(r, storage.From(r).Disk("public"), "avatars")
//
// Pass "" for directory to store at the disk root.
func (u *Upload) Store(ctx context.Context, disk *storage.Disk, directory string) (string, error) {
	name := randomName()
	if extension := u.Extension(); extension != "" {
		name += "." + extension
	}

	return u.StoreAs(ctx, disk, directory, name)
}

// StoreAs writes the uploaded file to disk at directory/name, overwriting any
// existing file, and returns the resulting path on disk. Do not pass the
// untrusted [Upload.Name] as name.
func (u *Upload) StoreAs(ctx context.Context, disk *storage.Disk, directory, name string) (string, error) {
	path := name
	if directory = strings.TrimSuffix(directory, "/"); directory != "" {
		path = directory + "/" + name
	}

	file, err := u.Open()
	if err != nil {
		return "", err
	}
	defer file.Close()

	if err := disk.WriteStream(ctx, path, file); err != nil {
		return "", err
	}

	return path, nil
}

// randomName returns 40 random letters and digits.
func randomName() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	name := make([]byte, 0, 40)
	random := make([]byte, 64)
	for len(name) < cap(name) {
		rand.Read(random)
		for _, b := range random {
			// Bytes past the last whole run of the alphabet would favor its
			// first letters.
			if int(b) < 256/len(alphabet)*len(alphabet) && len(name) < cap(name) {
				name = append(name, alphabet[int(b)%len(alphabet)])
			}
		}
	}

	return string(name)
}
