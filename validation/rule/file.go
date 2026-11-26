package rule

import (
	"path"
	"slices"
	"strings"

	"go.laravel.com/validation"
)

var (
	// File requires the field to be an uploaded [validation.File].
	File validation.Rule = upload("file", func(validation.File) bool { return true }, nil)
	// Image requires an uploaded JPEG, PNG, GIF, BMP, or WebP file, detected
	// from the file contents.
	Image validation.Rule = upload("image", func(file validation.File) bool {
		return slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/bmp", "image/webp"}, file.ContentType())
	}, nil)
)

// Mimes requires an uploaded file whose content-detected format matches one of
// extensions, such as Mimes("pdf", "zip"). Both "jpg" and "jpeg" match JPEG
// files.
func Mimes(extensions ...string) validation.Rule {
	return upload("mimes", func(file validation.File) bool {
		extension := file.Extension()
		return slices.ContainsFunc(extensions, func(want string) bool {
			return sameExtension(want, extension)
		})
	}, map[string]string{"values": joined(extensions)})
}

// MIMETypes requires an uploaded file whose content-detected MIME type matches
// one of types. Wildcard patterns such as "video/*" match any subtype in that
// family.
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

// Extensions requires an uploaded file whose client-supplied filename ends
// with one of extensions, such as Extensions("csv"). Because clients control
// filenames, combine Extensions with [Mimes] when the actual file format
// matters.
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
