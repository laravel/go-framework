package webtest

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"path/filepath"
	"strings"
)

// FakeFile returns a [File] of kilobytes*1024 zero bytes for uploading under
// form field via [Client.Upload], useful for testing file size validation
// rules such as max:
//
//	client.Upload("/documents", nil, webtest.FakeFile("document", "report.pdf", 6000)).
//		AssertInvalid("document")
//
// Because its bytes are zeros, content-type sniffing detects no media type. To
// test MIME or image validation rules, upload a real file or use [FakeImage].
// To send a generated file through package httpclient, pass its Content and
// Name to httpclient.AttachData.
func FakeFile(field, name string, kilobytes int) File {
	return File{Field: field, Name: name, Content: make([]byte, kilobytes*1024)}
}

// FakeImage returns a valid PNG [File] of width by height pixels for uploading
// under form field via [Client.Upload], useful for testing image dimension
// rules or image processing handlers:
//
//	client.Upload("/avatar", nil, webtest.FakeImage("avatar", "taylor.png", 640, 480)).
//		AssertRedirect("/profile")
//
// FakeImage panics if name does not end with .png (case-insensitive) or if PNG
// encoding fails.
func FakeImage(field, name string, width, height int) File {
	if !strings.EqualFold(filepath.Ext(name), ".png") {
		panic(fmt.Sprintf("webtest: a fake image is a PNG, so its name ends in .png, not %q: upload a file of your own for other formats", name))
	}

	var content bytes.Buffer
	if err := png.Encode(&content, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		panic(fmt.Sprintf("webtest: encoding a %dx%d image: %v", width, height, err))
	}

	return File{Field: field, Name: name, Content: content.Bytes()}
}
