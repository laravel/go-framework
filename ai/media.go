package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"path"
	"strconv"
	"strings"

	"go.laravel.com/storage"
	"go.laravel.com/str"
)

// StoreOption configures [ImageResponse.Store], [GeneratedImage.Store], and
// [AudioResponse.Store].
type StoreOption func(*storeConfig)

type storeConfig struct {
	disk string
}

// Disk targets a named storage disk (such as "public" or "s3") when storing
// generated images or audio.
func Disk(name string) StoreOption {
	return func(c *storeConfig) {
		c.disk = name
	}
}

func storeMedia(ctx context.Context, data []byte, mimeType, directory, name string, opts ...StoreOption) (string, error) {
	var cfg storeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if name == "" {
		name = str.Random(40) + "." + extensionForMime(mimeType)
	} else if path.Ext(name) == "" {
		name = name + "." + extensionForMime(mimeType)
	}
	directory = strings.Trim(directory, "/")
	target := strings.TrimLeft(name, "/")
	if directory != "" {
		target = directory + "/" + target
	}
	disk := storage.From(ctx)
	if cfg.disk != "" {
		disk = disk.Disk(cfg.disk)
	}
	if err := disk.Put(ctx, target, data); err != nil {
		return "", err
	}
	return target, nil
}

func mimeTypeEssence(mimeType string) string {
	base, _, _ := strings.Cut(mimeType, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

func extensionForMime(mimeType string) string {
	base := mimeTypeEssence(mimeType)
	switch base {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	case "audio/wav", "audio/x-wav":
		return "wav"
	case "audio/opus":
		return "opus"
	case "audio/pcm", "audio/l16":
		return "pcm"
	case "audio/ogg":
		return "ogg"
	case "audio/flac":
		return "flac"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "m4a"
	case "audio/webm", "video/webm":
		return "webm"
	case "video/mp4":
		return "mp4"
	case "audio/ulaw":
		return "ulaw"
	case "audio/alaw":
		return "alaw"
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	default:
		if strings.HasPrefix(base, "audio/") {
			return "mp3"
		}
		return "png"
	}
}

func sniffImageMime(data []byte, fallback string) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	}
	if fallback != "" {
		return fallback
	}
	return "image/png"
}

func mediaDataURL(data []byte, mimeType string) string {
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func decodeBase64Payload(provider, encoded, label string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, &ProviderError{
			Provider: provider,
			Message:  fmt.Sprintf("invalid base64 %s: %v", label, err),
		}
	}
	return raw, nil
}

// pcmToWAV wraps raw little-endian linear PCM audio bytes in a 44-byte RIFF/WAVE header.
func pcmToWAV(pcm []byte, sampleRate uint32, channels, bitsPerSample uint16) []byte {
	dataSize := uint32(min(len(pcm), int(^uint32(0))))
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := sampleRate * uint32(blockAlign)

	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], dataSize+36)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM format
	binary.LittleEndian.PutUint16(out[22:24], channels)
	binary.LittleEndian.PutUint32(out[24:28], sampleRate)
	binary.LittleEndian.PutUint32(out[28:32], byteRate)
	binary.LittleEndian.PutUint16(out[32:34], blockAlign)
	binary.LittleEndian.PutUint16(out[34:36], bitsPerSample)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], dataSize)
	copy(out[44:], pcm)
	return out
}

type multipartFile struct {
	field    string
	filename string
	mimeType string
	data     []byte
}

type formField struct {
	key   string
	value string
}

func appendFormOption(fields *[]formField, key string, value any) {
	if value == nil {
		return
	}
	switch v := value.(type) {
	case string:
		*fields = append(*fields, formField{key: key, value: v})
	case bool:
		*fields = append(*fields, formField{key: key, value: strconv.FormatBool(v)})
	case float64:
		*fields = append(*fields, formField{key: key, value: strconv.FormatFloat(v, 'f', -1, 64)})
	case int:
		*fields = append(*fields, formField{key: key, value: strconv.Itoa(v)})
	case int64:
		*fields = append(*fields, formField{key: key, value: strconv.FormatInt(v, 10)})
	case []any:
		fieldKey := key
		if !strings.HasSuffix(fieldKey, "[]") {
			fieldKey += "[]"
		}
		for _, item := range v {
			appendFormOption(fields, fieldKey, item)
		}
	case []string:
		fieldKey := key
		if !strings.HasSuffix(fieldKey, "[]") {
			fieldKey += "[]"
		}
		for _, item := range v {
			*fields = append(*fields, formField{key: fieldKey, value: item})
		}
	default:
		if raw, err := json.Marshal(v); err == nil {
			*fields = append(*fields, formField{key: key, value: string(raw)})
		}
	}
}

func buildMultipartBody(fields []formField, files []multipartFile) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	for _, f := range files {
		h := make(textproto.MIMEHeader)
		name := f.filename
		if name == "" {
			name = "file." + extensionForMime(f.mimeType)
		}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(f.field), escapeQuotes(path.Base(name))))
		if mime := mimeTypeEssence(f.mimeType); mime != "" {
			h.Set("Content-Type", mime)
		} else {
			h.Set("Content-Type", "application/octet-stream")
		}
		pw, err := mw.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := io.Copy(pw, bytes.NewReader(f.data)); err != nil {
			return nil, "", err
		}
	}
	for _, f := range fields {
		if err := mw.WriteField(f.key, f.value); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

func resolvedAttachmentBytes(att Attachment) ([]byte, string, error) {
	if att.Data != "" {
		raw, err := base64.StdEncoding.DecodeString(att.Data)
		if err != nil {
			return nil, "", fmt.Errorf("ai: decoding attachment data: %w", err)
		}
		name := att.Filename
		if name == "" {
			name = "file." + extensionForMime(att.MediaType)
		}
		return raw, name, nil
	}
	return nil, "", fmt.Errorf("ai: attachment has no resolved bytes (remote URL attachments aren't supported for this endpoint)")
}

func audioMimeForFormat(format string) string {
	switch strings.ToLower(format) {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}

func imageMimeForFormat(format string) string {
	switch strings.ToLower(format) {
	case "jpeg", "jpg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	default:
		return "image/png"
	}
}
