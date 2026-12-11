package telemetry

import (
	"net/url"
	"slices"
	"strings"
)

// RedactQuery returns rawQuery with the values of the sensitive parameters
// replaced by REDACTED, matching each name as it decodes, so %73ig is sig.
// Every name stays, as do parameters without a value. With no sensitive
// names, every value is replaced.
func RedactQuery(rawQuery string, sensitive []string) string {
	params := strings.Split(rawQuery, "&")
	for i, param := range params {
		name, _, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		decoded, err := url.QueryUnescape(name)
		if err != nil {
			decoded = name
		}
		if len(sensitive) == 0 || slices.Contains(sensitive, decoded) {
			params[i] = name + "=REDACTED"
		}
	}

	return strings.Join(params, "&")
}
