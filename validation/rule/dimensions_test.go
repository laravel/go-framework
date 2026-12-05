package rule_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json/jsontext"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

func TestDimensionsRule(t *testing.T) {
	type form struct {
		Image validation.File `json:"image"`
	}

	validate := func(r rule.DimensionsRule, file validation.File) []string {
		t.Helper()
		var f form
		errs := mustValidate(t, validation.For(&f, rule.Field(&f.Image, r)), validation.Input{
			Target: &f,
			Files:  map[jsontext.Pointer][]validation.File{"/image": {file}},
		})

		return errs.Messages("image")
	}
	invalid := []string{"The image field has invalid image dimensions."}
	threeByTwo := encodedImage(t, "image/png", 3, 2)

	t.Run("matches Laravel Classic on a 3 by 2 image", func(t *testing.T) {
		for _, test := range []struct {
			name string
			rule rule.DimensionsRule
			want []string
		}{
			{"min width 1", rule.Dimensions.MinWidth(1), nil},
			{"min width 5", rule.Dimensions.MinWidth(5), invalid},
			{"max width 10", rule.Dimensions.MaxWidth(10), nil},
			{"max width 1", rule.Dimensions.MaxWidth(1), invalid},
			{"min height 1", rule.Dimensions.MinHeight(1), nil},
			{"min height 5", rule.Dimensions.MinHeight(5), invalid},
			{"max height 10", rule.Dimensions.MaxHeight(10), nil},
			{"max height 1", rule.Dimensions.MaxHeight(1), invalid},
			{"width 3", rule.Dimensions.Width(3), nil},
			{"width 4", rule.Dimensions.Width(4), invalid},
			{"height 2", rule.Dimensions.Height(2), nil},
			{"height 3", rule.Dimensions.Height(3), invalid},
			{"min height 2 and ratio 3/2", rule.Dimensions.MinHeight(2).Ratio(3.0 / 2), nil},
			{"ratio 1.5", rule.Dimensions.Ratio(1.5), nil},
			{"ratio 1", rule.Dimensions.Ratio(1), invalid},
		} {
			if diff := cmp.Diff(test.want, validate(test.rule, threeByTwo)); diff != "" {
				t.Errorf("%s: errors differ (-want +got):\n%s", test.name, diff)
			}
		}
	})

	t.Run("ratio allows a difference that shrinks as the image grows", func(t *testing.T) {
		for _, test := range []struct {
			width, height int
			ratio         float64
			want          []string
		}{
			{64, 65, 1, invalid},
			{1000, 667, 1.5, nil},
			{1000, 670, 1.5, invalid},
		} {
			got := validate(rule.Dimensions.Ratio(test.ratio), encodedImage(t, "image/png", test.width, test.height))
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("%dx%d with ratio %v: errors differ (-want +got):\n%s", test.width, test.height, test.ratio, diff)
			}
		}
	})

	t.Run("reads every format Image accepts", func(t *testing.T) {
		bmp := func(header []byte) stubFile { return stubFile{contentType: "image/bmp", content: header} }
		webp := func(chunk string) stubFile {
			return stubFile{contentType: "image/webp", content: webpHeader(chunk, 3, 2)}
		}
		for name, file := range map[string]stubFile{
			"jpeg":                encodedImage(t, "image/jpeg", 3, 2),
			"gif":                 encodedImage(t, "image/gif", 3, 2),
			"bmp":                 bmp(bmpHeader(3, 2)),
			"top-down bmp":        bmp(bmpHeader(3, -2)),
			"core bmp":            bmp(bmpCoreHeader(3, 2)),
			"lossy webp":          webp("VP8 "),
			"lossless webp":       webp("VP8L"),
			"short lossless webp": {contentType: "image/webp", content: webpHeader("VP8L", 3, 2)[:25]},
			"extended webp":       webp("VP8X"),
		} {
			if got := validate(rule.Dimensions.Width(3).Height(2), file); got != nil {
				t.Errorf("%s: got %q, want it read as 3 by 2", name, got)
			}
		}
	})

	t.Run("fails a file it can't read a size from", func(t *testing.T) {
		for name, file := range map[string]stubFile{
			"text":                    {contentType: "text/plain", content: []byte("3 by 2")},
			"svg":                     {contentType: "image/svg+xml", content: []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="3" height="2"/>`)},
			"truncated png":           {contentType: "image/png", content: threeByTwo.content[:12]},
			"truncated bmp":           {contentType: "image/bmp", content: bmpHeader(3, 2)[:20]},
			"unknown webp":            {contentType: "image/webp", content: webpHeader("VP9 ", 3, 2)},
			"truncated lossless webp": {contentType: "image/webp", content: webpHeader("VP8L", 3, 2)[:24]},
			"truncated lossy webp":    {contentType: "image/webp", content: webpHeader("VP8 ", 3, 2)[:29]},
		} {
			if diff := cmp.Diff(invalid, validate(rule.Dimensions.MinWidth(1), file)); diff != "" {
				t.Errorf("%s: errors differ (-want +got):\n%s", name, diff)
			}
		}
	})

	t.Run("message replaces the default", func(t *testing.T) {
		got := validate(rule.Dimensions.MinWidth(5).Message("Too narrow."), threeByTwo)
		if diff := cmp.Diff([]string{"Too narrow."}, got); diff != "" {
			t.Errorf("errors differ (-want +got):\n%s", diff)
		}
	})

	t.Run("panics without a limit", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "rule.Dimensions") {
				t.Errorf("recovered %v, want a panic that names rule.Dimensions", r)
			}
		}()
		validate(rule.Dimensions.Message("Wrong size."), threeByTwo)
	})
}

// encodedImage returns a width by height image encoded as contentType.
func encodedImage(t *testing.T, contentType string, width, height int) stubFile {
	t.Helper()

	img := image.NewGray(image.Rect(0, 0, width, height))
	var buf bytes.Buffer
	var err error
	switch contentType {
	case "image/png":
		err = png.Encode(&buf, img)
	case "image/jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "image/gif":
		err = gif.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}

	return stubFile{contentType: contentType, content: buf.Bytes()}
}

// bmpHeader returns the start of a BMP with a BITMAPINFOHEADER.
func bmpHeader(width, height int32) []byte {
	b := make([]byte, 30)
	copy(b, "BM")
	binary.LittleEndian.PutUint32(b[14:], 40)
	binary.LittleEndian.PutUint32(b[18:], uint32(width))
	binary.LittleEndian.PutUint32(b[22:], uint32(height))

	return b
}

// bmpCoreHeader returns the start of a BMP with a 12-byte BITMAPCOREHEADER,
// whose sizes are 16 bits.
func bmpCoreHeader(width, height uint16) []byte {
	b := make([]byte, 26)
	copy(b, "BM")
	binary.LittleEndian.PutUint32(b[14:], 12)
	binary.LittleEndian.PutUint16(b[18:], width)
	binary.LittleEndian.PutUint16(b[20:], height)

	return b
}

// webpHeader returns the start of a WebP whose first chunk is chunk.
func webpHeader(chunk string, width, height int) []byte {
	b := make([]byte, 30)
	copy(b, "RIFF")
	copy(b[8:], "WEBP"+chunk)
	switch chunk {
	case "VP8 ":
		copy(b[23:], []byte{0x9d, 0x01, 0x2a})
		binary.LittleEndian.PutUint16(b[26:], uint16(width))
		binary.LittleEndian.PutUint16(b[28:], uint16(height))
	case "VP8L":
		b[20] = 0x2f
		binary.LittleEndian.PutUint32(b[21:], uint32(width-1)|uint32(height-1)<<14)
	case "VP8X":
		b[24], b[25], b[26] = byte(width-1), byte((width-1)>>8), byte((width-1)>>16)
		b[27], b[28], b[29] = byte(height-1), byte((height-1)>>8), byte((height-1)>>16)
	}

	return b
}
