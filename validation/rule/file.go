package rule

import (
	"path"
	"slices"
	"strings"

	"go.laravel.com/validation"
)

var (
	// File passes an uploaded file.
	File validation.Rule = upload("file", func(validation.File) bool { return true }, nil)
	// Image passes a JPEG, PNG, GIF, BMP, or WebP image, judged by the
	// file's bytes.
	Image validation.Rule = upload("image", func(file validation.File) bool {
		return slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/bmp", "image/webp"}, file.ContentType())
	}, nil)
)

// Mimes passes a file whose bytes are one of the formats, named by
// extension, such as Mimes("pdf", "zip"). jpg and jpeg name the same format.
func Mimes(extensions ...string) validation.Rule {
	return upload("mimes", func(file validation.File) bool {
		extension := file.Extension()
		return slices.ContainsFunc(extensions, func(want string) bool {
			return sameExtension(want, extension)
		})
	}, map[string]string{"values": joined(extensions)})
}

// MIMETypes passes a file whose bytes are one of the MIME types. A type
// such as video/* passes any video.
func MIMETypes(types ...string) validation.Rule {
	return upload("mimetypes", func(file validation.File) bool {
		detected := file.ContentType()
		return slices.ContainsFunc(types, func(want string) bool {
			if family, ok := strings.CutSuffix(want, "/*"); ok {
				return strings.HasPrefix(detected, family+"/")
			}
			return detected == want
		})
	}, map[string]string{"values": joined(types)})
}

// Extensions passes a file whose name has one of the extensions, such as
// Extensions("csv"). The client chooses the name, so pair it with Mimes
// when the format matters.
func Extensions(extensions ...string) validation.Rule {
	return upload("extensions", func(file validation.File) bool {
		extension := strings.TrimPrefix(path.Ext(file.Name()), ".")
		return slices.ContainsFunc(extensions, func(want string) bool { return strings.EqualFold(want, extension) })
	}, map[string]string{"values": joined(extensions)})
}

func upload(name string, passes func(validation.File) bool, replace map[string]string) validation.Rule {
	return check{
		name: name,
		passes: func(f validation.Field) bool {
			file, ok := f.File()
			return ok && passes(file)
		},
		replace: fixed(replace),
	}
}

func sameExtension(a, b string) bool {
	normalize := func(extension string) string {
		extension = strings.ToLower(strings.TrimPrefix(extension, "."))
		if extension == "jpeg" {
			return "jpg"
		}
		return extension
	}

	return normalize(a) == normalize(b)
}
