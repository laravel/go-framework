package rule

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"

	"go.laravel.com/validation"
)

// Dimensions requires an uploaded image whose size in pixels meets the limits
// chained on it with [DimensionsRule.Width], [DimensionsRule.Height],
// [DimensionsRule.MinWidth], [DimensionsRule.MaxWidth],
// [DimensionsRule.MinHeight], [DimensionsRule.MaxHeight], or
// [DimensionsRule.Ratio], such as a square avatar at least 200 pixels wide:
//
//	rule.Field(&f.Avatar, rule.Required, rule.Image, rule.Dimensions.MinWidth(200).Ratio(1))
//
// The size comes from the image's header. Dimensions reads JPEG, PNG, GIF,
// BMP, and WebP files, the formats [Image] accepts, and fails anything else,
// including SVG. Dimensions panics when it has no limits.
var Dimensions = DimensionsRule{}

// DimensionsRule is the [validation.Rule] for [Dimensions].
type DimensionsRule struct {
	width, height        int
	minWidth, maxWidth   int
	minHeight, maxHeight int
	ratio                float64
	message              string
}

// Width returns a copy of d requiring the image to be exactly n pixels wide.
func (d DimensionsRule) Width(n int) DimensionsRule {
	d.width = n

	return d
}

// Height returns a copy of d requiring the image to be exactly n pixels high.
func (d DimensionsRule) Height(n int) DimensionsRule {
	d.height = n

	return d
}

// MinWidth returns a copy of d requiring the image to be at least n pixels
// wide.
func (d DimensionsRule) MinWidth(n int) DimensionsRule {
	d.minWidth = n

	return d
}

// MaxWidth returns a copy of d requiring the image to be at most n pixels
// wide.
func (d DimensionsRule) MaxWidth(n int) DimensionsRule {
	d.maxWidth = n

	return d
}

// MinHeight returns a copy of d requiring the image to be at least n pixels
// high.
func (d DimensionsRule) MinHeight(n int) DimensionsRule {
	d.minHeight = n

	return d
}

// MaxHeight returns a copy of d requiring the image to be at most n pixels
// high.
func (d DimensionsRule) MaxHeight(n int) DimensionsRule {
	d.maxHeight = n

	return d
}

// Ratio returns a copy of d requiring the image's width divided by its height
// to be ratio, such as 3.0/2 or 1.5. As in Laravel Classic, the ratio may be
// off by 1 / (max((width + height) / 2, height) + 1), so a 1000 by 667 image
// passes 3.0/2.
func (d DimensionsRule) Ratio(ratio float64) DimensionsRule {
	d.ratio = ratio

	return d
}

// Message returns a copy of d that reports text when validation fails.
func (d DimensionsRule) Message(text string) DimensionsRule {
	d.message = text

	return d
}

// Validate checks that f holds an image within d's limits.
func (d DimensionsRule) Validate(ctx context.Context, f validation.Field) error {
	if d.Message("") == (DimensionsRule{}) {
		panic("validation: rule.Dimensions requires a limit, such as rule.Dimensions.MinWidth(100)")
	}

	return upload("dimensions", d.fits, nil).Message(d.message).Validate(ctx, f)
}

func (d DimensionsRule) fits(file validation.File) bool {
	width, height, ok := imageSize(file)
	if !ok {
		return false
	}
	tolerance := 1 / (max(float64(width+height)/2, float64(height)) + 1)

	return (d.width == 0 || width == d.width) &&
		(d.height == 0 || height == d.height) &&
		width >= d.minWidth && height >= d.minHeight &&
		(d.maxWidth == 0 || width <= d.maxWidth) &&
		(d.maxHeight == 0 || height <= d.maxHeight) &&
		(d.ratio == 0 || math.Abs(d.ratio-float64(width)/float64(height)) <= tolerance)
}

var configDecoders = map[string]func(io.Reader) (image.Config, error){
	"image/jpeg": jpeg.DecodeConfig,
	"image/png":  png.DecodeConfig,
	"image/gif":  gif.DecodeConfig,
}

// imageSize reads an image's width and height from its header, without
// decoding its pixels.
func imageSize(file validation.File) (width, height int, ok bool) {
	r, err := file.Open()
	if err != nil {
		return 0, 0, false
	}
	defer r.Close()

	if decode, known := configDecoders[file.ContentType()]; known {
		config, err := decode(r)
		return config.Width, config.Height, err == nil && config.Width > 0 && config.Height > 0
	}

	header := make([]byte, 30)
	n, _ := io.ReadFull(r, header)
	switch file.ContentType() {
	case "image/bmp":
		width, height = bmpSize(header[:n])
	case "image/webp":
		width, height = webpSize(header[:n])
	}

	return width, height, width > 0 && height > 0
}

// bmpSize reads a BMP's size from its info header, which is a 12-byte
// BITMAPCOREHEADER with 16-bit sizes or a later header with 32-bit ones. A
// negative height means the rows are stored top-down.
func bmpSize(header []byte) (width, height int) {
	if len(header) < 26 || string(header[:2]) != "BM" {
		return 0, 0
	}
	le := binary.LittleEndian
	if le.Uint32(header[14:]) == 12 {
		return int(le.Uint16(header[18:])), int(le.Uint16(header[20:]))
	}
	width, height = int(int32(le.Uint32(header[18:]))), int(int32(le.Uint32(header[22:])))

	return width, max(height, -height)
}

// webpSize reads a WebP's size from its first chunk: VP8 for a lossy image,
// VP8L for a lossless one, or VP8X for the extended format's canvas.
func webpSize(header []byte) (width, height int) {
	if len(header) < 16 || string(header[:4]) != "RIFF" || string(header[8:12]) != "WEBP" {
		return 0, 0
	}
	le := binary.LittleEndian
	switch string(header[12:16]) {
	case "VP8 ":
		if len(header) < 30 || !bytes.Equal(header[23:26], []byte{0x9d, 0x01, 0x2a}) {
			return 0, 0
		}
		return int(le.Uint16(header[26:]) & 0x3fff), int(le.Uint16(header[28:]) & 0x3fff)
	case "VP8L":
		if len(header) < 25 || header[20] != 0x2f {
			return 0, 0
		}
		bits := le.Uint32(header[21:])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1
	case "VP8X":
		if len(header) < 30 {
			return 0, 0
		}
		return (int(header[24]) | int(header[25])<<8 | int(header[26])<<16) + 1,
			(int(header[27]) | int(header[28])<<8 | int(header[29])<<16) + 1
	}

	return 0, 0
}
