// Package disposition formats filenames for HTTP responses and signed URLs.
package disposition

import (
	"fmt"
	"strings"
)

// Format returns a Content-Disposition value with an ASCII filename and,
// when that differs from name, the exact name in filename* per RFC 6266.
func Format(kind, name string) string {
	var fallback strings.Builder
	for _, char := range name {
		switch {
		case char == '%':
		case char < ' ' || char >= 0x7f || char == '"' || char == '\\' || char == '/':
			fallback.WriteByte('_')
		default:
			fallback.WriteRune(char)
		}
	}

	ascii := fallback.String()
	value := fmt.Sprintf(`%s; filename="%s"`, kind, ascii)
	if ascii == name {
		return value
	}

	var exact strings.Builder
	for _, b := range []byte(name) {
		if '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || strings.IndexByte("!#$&+-.^_`|~", b) >= 0 {
			exact.WriteByte(b)
		} else {
			fmt.Fprintf(&exact, "%%%02X", b)
		}
	}

	return value + "; filename*=UTF-8''" + exact.String()
}
