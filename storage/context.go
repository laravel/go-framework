package storage

import (
	"context"
	"io"
	"iter"
	"time"

	"go.laravel.com/internal/scope"
)

// Put does what [Disk.Put] does, on the default disk of the
// application that ctx carries.
func Put(ctx context.Context, path string, contents []byte) error {
	return from(ctx, "storage.Put").Put(ctx, path, contents)
}

// Get does what [Disk.Get] does, on the default disk of the
// application that ctx carries.
func Get(ctx context.Context, path string) ([]byte, error) {
	return from(ctx, "storage.Get").Get(ctx, path)
}

// GetWithLimit does what [Disk.GetWithLimit] does, on the default disk of the
// application that ctx carries.
func GetWithLimit(ctx context.Context, path string, limit int64) ([]byte, error) {
	return from(ctx, "storage.GetWithLimit").GetWithLimit(ctx, path, limit)
}

// JSON does what [Disk.JSON] does, on the default disk of the
// application that ctx carries.
func JSON(ctx context.Context, path string, dst any) error {
	return from(ctx, "storage.JSON").JSON(ctx, path, dst)
}

// ReadStream does what [Disk.ReadStream] does, on the default disk of the
// application that ctx carries.
func ReadStream(ctx context.Context, path string) (*File, error) {
	return from(ctx, "storage.ReadStream").ReadStream(ctx, path)
}

// WriteStream does what [Disk.WriteStream] does, on the default disk of the
// application that ctx carries.
func WriteStream(ctx context.Context, path string, r io.Reader) error {
	return from(ctx, "storage.WriteStream").WriteStream(ctx, path, r)
}

// Exists does what [Disk.Exists] does, on the default disk of the
// application that ctx carries.
func Exists(ctx context.Context, path string) (bool, error) {
	return from(ctx, "storage.Exists").Exists(ctx, path)
}

// Missing does what [Disk.Missing] does, on the default disk of the
// application that ctx carries.
func Missing(ctx context.Context, path string) (bool, error) {
	return from(ctx, "storage.Missing").Missing(ctx, path)
}

// Delete does what [Disk.Delete] does, on the default disk of the
// application that ctx carries.
func Delete(ctx context.Context, path string) error {
	return from(ctx, "storage.Delete").Delete(ctx, path)
}

// Copy does what [Disk.Copy] does, on the default disk of the
// application that ctx carries.
func Copy(ctx context.Context, path, destination string) error {
	return from(ctx, "storage.Copy").Copy(ctx, path, destination)
}

// Move does what [Disk.Move] does, on the default disk of the
// application that ctx carries.
func Move(ctx context.Context, path, destination string) error {
	return from(ctx, "storage.Move").Move(ctx, path, destination)
}

// CopyToDisk does what [Disk.CopyToDisk] does, on the default disk of the
// application that ctx carries.
func CopyToDisk(ctx context.Context, path string, to *Disk, as string) error {
	return from(ctx, "storage.CopyToDisk").CopyToDisk(ctx, path, to, as)
}

// MoveToDisk does what [Disk.MoveToDisk] does, on the default disk of the
// application that ctx carries.
func MoveToDisk(ctx context.Context, path string, to *Disk, as string) error {
	return from(ctx, "storage.MoveToDisk").MoveToDisk(ctx, path, to, as)
}

// Size does what [Disk.Size] does, on the default disk of the
// application that ctx carries.
func Size(ctx context.Context, path string) (int64, error) {
	return from(ctx, "storage.Size").Size(ctx, path)
}

// LastModified does what [Disk.LastModified] does, on the default disk of the
// application that ctx carries.
func LastModified(ctx context.Context, path string) (time.Time, error) {
	return from(ctx, "storage.LastModified").LastModified(ctx, path)
}

// MimeType does what [Disk.MimeType] does, on the default disk of the
// application that ctx carries.
func MimeType(ctx context.Context, path string) (string, error) {
	return from(ctx, "storage.MimeType").MimeType(ctx, path)
}

// Files does what [Disk.Files] does, on the default disk of the
// application that ctx carries.
func Files(ctx context.Context, directory string) iter.Seq2[string, error] {
	return from(ctx, "storage.Files").Files(ctx, directory)
}

// AllFiles does what [Disk.AllFiles] does, on the default disk of the
// application that ctx carries.
func AllFiles(ctx context.Context, directory string) iter.Seq2[string, error] {
	return from(ctx, "storage.AllFiles").AllFiles(ctx, directory)
}

// Directories does what [Disk.Directories] does, on the default disk of the
// application that ctx carries.
func Directories(ctx context.Context, directory string) iter.Seq2[string, error] {
	return from(ctx, "storage.Directories").Directories(ctx, directory)
}

// AllDirectories does what [Disk.AllDirectories] does, on the default disk of the
// application that ctx carries.
func AllDirectories(ctx context.Context, directory string) iter.Seq2[string, error] {
	return from(ctx, "storage.AllDirectories").AllDirectories(ctx, directory)
}

// MakeDirectory does what [Disk.MakeDirectory] does, on the default disk of the
// application that ctx carries.
func MakeDirectory(ctx context.Context, path string) error {
	return from(ctx, "storage.MakeDirectory").MakeDirectory(ctx, path)
}

// DirectoryExists does what [Disk.DirectoryExists] does, on the default disk of the
// application that ctx carries.
func DirectoryExists(ctx context.Context, path string) (bool, error) {
	return from(ctx, "storage.DirectoryExists").DirectoryExists(ctx, path)
}

// DeleteDirectory does what [Disk.DeleteDirectory] does, on the default disk of the
// application that ctx carries.
func DeleteDirectory(ctx context.Context, path string) error {
	return from(ctx, "storage.DeleteDirectory").DeleteDirectory(ctx, path)
}

// URL does what [Disk.URL] does, on the default disk of the
// application that ctx carries.
func URL(ctx context.Context, path string) (string, error) {
	return from(ctx, "storage.URL").URL(ctx, path)
}

// TemporaryURL does what [Disk.TemporaryURL] does, on the default disk of the
// application that ctx carries.
func TemporaryURL(ctx context.Context, path string, lifetime time.Duration) (string, error) {
	return from(ctx, "storage.TemporaryURL").TemporaryURL(ctx, path, lifetime)
}

// TemporaryUploadURL does what [Disk.TemporaryUploadURL] does, on the default disk of the
// application that ctx carries.
func TemporaryUploadURL(ctx context.Context, path string, lifetime time.Duration) (SignedRequest, error) {
	return from(ctx, "storage.TemporaryUploadURL").TemporaryUploadURL(ctx, path, lifetime)
}

// from returns the default disk of the application that ctx carries.
// function names the exported function that needed it, for the panic.
func from(ctx context.Context, function string) *Disk {
	return scope.Get[interface{ Storage() *Disk }](ctx, function).Storage()
}

// Use returns the disk named name, which it finds in the application that
// the context of each call carries, so a handler names the context once:
//
//	err := storage.Use("s3").Put(r, "reports/monthly.csv", report)
//
// Its methods that take no context, such as [Disk.Open] and [Disk.Build],
// need a disk from [From]. A call panics when its context doesn't carry the
// application, or when the application has no disk named name.
func Use(name string) *Disk {
	return &Disk{name: name}
}

// in returns d, or for a disk from [Use], the disk it names in the
// application that ctx carries. Each method that reads d's fields calls it
// first, and the methods built on those don't need to.
func (d *Disk) in(ctx context.Context) *Disk {
	if d.driver != nil {
		return d
	}

	return from(ctx, "storage.Use").Disk(d.name)
}
