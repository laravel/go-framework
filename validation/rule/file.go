package rule

import (
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"slices"
	"strconv"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"go.laravel.com/validation"
)

var (
	// File requires the field to be an uploaded [validation.File].
	File = upload("file", func(validation.File) bool { return true }, nil)
	// Image requires an uploaded JPEG, PNG, GIF, BMP, or WebP file, detected
	// from the file contents.
	Image = upload("image", func(file validation.File) bool {
		return slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/bmp", "image/webp"}, file.ContentType())
	}, nil)
)

// Mimes requires an uploaded file whose content-detected format matches one of
// types. Each entry may be a file extension such as "pdf", a MIME type such as
// "application/pdf", or a wildcard family such as "video/*". Both "jpg" and
// "jpeg" match JPEG files.
func Mimes(types ...string) Check {
	return upload("mimes", func(file validation.File) bool {
		extension := file.Extension()
		detected := file.ContentType()
		return slices.ContainsFunc(types, func(want string) bool {
			if strings.Contains(want, "/") {
				return matchesMIME(want, detected)
			}
			return sameExtension(want, extension)
		})
	}, map[string]string{"values": strings.Join(types, ", ")})
}

// Extensions requires an uploaded file whose client-supplied filename ends
// with one of extensions, such as Extensions("csv"). Because clients control
// filenames, combine Extensions with [Mimes] when the actual file format
// matters.
func Extensions(extensions ...string) Check {
	return upload("extensions", func(file validation.File) bool {
		extension := strings.TrimPrefix(path.Ext(file.Name()), ".")
		return extension != "" && slices.ContainsFunc(extensions, func(want string) bool {
			return strings.EqualFold(strings.TrimPrefix(want, "."), extension)
		})
	}, map[string]string{"values": strings.Join(extensions, ", ")})
}

// MaxDimensions requires an uploaded image to have a width no greater than
// maxWidth pixels and a height no greater than maxHeight pixels. It calls
// image.DecodeConfig, which reads only the image header without allocating a
// pixel buffer, making it safe to call before image.Decode on untrusted input.
//
// Decoders for all five formats accepted by [Image] — JPEG, PNG, GIF, BMP,
// and WebP — are registered automatically. The rule reports a failure when
// the file cannot be decoded as a recognised image format.
func MaxDimensions(maxWidth, maxHeight int) Check {
	return upload("dimensions", func(file validation.File) bool {
		rc, err := file.Open()
		if err != nil {
			return false
		}
		defer rc.Close()
		cfg, _, err := image.DecodeConfig(rc)
		if err != nil {
			return false
		}
		return cfg.Width <= maxWidth && cfg.Height <= maxHeight
	}, map[string]string{
		"width":  strconv.Itoa(maxWidth),
		"height": strconv.Itoa(maxHeight),
	})
}

func upload(name string, passes func(validation.File) bool, replace map[string]string) Check {
	return Check{
		name: name,
		passes: func(f validation.Field) bool {
			file, ok := f.File()
			return ok && passes(file)
		},
		replace: fixed(replace),
	}
}

func matchesMIME(want, detected string) bool {
	if detected == "" {
		return false
	}
	if family, ok := strings.CutSuffix(want, "/*"); ok {
		detectedFamily, _, hasSlash := strings.Cut(detected, "/")
		return hasSlash && family != "" && strings.EqualFold(detectedFamily, family)
	}

	return strings.EqualFold(detected, want)
}

func sameExtension(a, b string) bool {
	normalize := func(extension string) string {
		extension = strings.ToLower(strings.TrimPrefix(extension, "."))
		if extension == "jpeg" {
			return "jpg"
		}
		return extension
	}

	a, b = normalize(a), normalize(b)
	return a != "" && a == b
}
