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

// An Upload is an uploaded file. The framework keeps it in a temporary file
// until the response has been sent, so copy it somewhere to keep it.
type Upload struct {
	// Name is the name the client gave the file, without any directory.
	// The client chooses it, so don't use it as a path.
	Name string
	// Size is the file's length in bytes.
	Size int64

	path string
}

// Open opens the file for reading.
func (u *Upload) Open() (*os.File, error) {
	return os.Open(u.path)
}

// Path returns where the file is kept until the request ends.
func (u *Upload) Path() string {
	return u.path
}

// ContentType returns the file's content type, such as image/png, worked out
// from its bytes. The type the client claims is not trusted.
func (u *Upload) ContentType() string {
	contentType, _, _ := strings.Cut(u.detect().String(), ";")

	return contentType
}

// Extension returns the extension that fits the file's bytes, such as png,
// or "" when the type is unknown.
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

// Attachment returns the file as an attachment for an outgoing request,
// sent with its original name and the content type its bytes show:
//
//	res, err := httpclient.Attach("photo", form.Photo.Attachment()).Post(r, "https://storage.example.com/photos")
//
// Send it while you handle the request it came with, because the file is
// deleted once that request is done.
func (u *Upload) Attachment() httpclient.Attachment {
	return httpclient.AttachFile(u.path).As(u.Name).WithMime(u.ContentType())
}

// Store saves the file on disk in directory, under a random 40-character
// name that ends with the file's [Upload.Extension], and returns its path
// on the disk, for you to keep in your database:
//
//	path, err := form.Avatar.Store(r, storage.From(r).Disk("public"), "avatars")
//
// An empty directory is the disk's root.
func (u *Upload) Store(ctx context.Context, disk *storage.Disk, directory string) (string, error) {
	name := randomName()
	if extension := u.Extension(); extension != "" {
		name += "." + extension
	}

	return u.StoreAs(ctx, disk, directory, name)
}

// StoreAs saves the file on disk as directory/name, replacing any file
// there, and returns its path on the disk. Never pass [Upload.Name], which
// the client chooses: one user could name an upload after another's file
// and replace it.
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
