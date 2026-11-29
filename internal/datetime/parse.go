// Package datetime parses calendar dates and timestamps for request validation.
package datetime

import (
	"strings"
	"time"
)

// Date reads a calendar date such as 2026-02-28, with a year from 0001.
func Date(text string) (time.Time, bool) {
	if len(text) != 10 || text[4] != '-' || text[7] != '-' || text[:4] == "0000" || !digitsAt(text, 0, 4, 5, 7, 8, 10) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.DateOnly, text)

	return t, err == nil
}

// latestInstant is the latest timestamp that every UTC offset can show with
// a four-digit year.
var latestInstant = time.Date(9999, 12, 30, 22, 0, 0, 999999999, time.UTC)

// Time reads an RFC 3339 timestamp with seconds and an offset, such as
// 2026-02-28T09:30:00Z or 2026-02-28T09:30:00.5-05:00.
func Time(text string) (time.Time, bool) {
	if len(text) < 20 || text[4] != '-' || text[7] != '-' || text[10] != 'T' && text[10] != 't' || text[13] != ':' || text[16] != ':' ||
		!digitsAt(text, 0, 4, 5, 7, 8, 10, 11, 13, 14, 16, 17, 19) || text[11:13] >= "24" || text[14:16] >= "60" || text[17:19] >= "60" {
		return time.Time{}, false
	}
	end := 19
	if text[end] == '.' {
		start := end + 1
		end = start
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			end++
		}
		if end-start < 1 || end-start > 9 {
			return time.Time{}, false
		}
	}
	switch offset := text[end:]; {
	case offset == "Z" || offset == "z":
	case len(offset) == 6 && (offset[0] == '+' || offset[0] == '-') && offset[3] == ':' && digitsAt(offset, 1, 3, 4, 6) && offset[1:3] < "24" && offset[4:6] < "60":
	default:
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.ToUpper(text))

	return t, err == nil && !t.After(latestInstant)
}

func digitsAt(text string, bounds ...int) bool {
	for i := 0; i < len(bounds); i += 2 {
		for _, c := range []byte(text[bounds[i]:bounds[i+1]]) {
			if c < '0' || c > '9' {
				return false
			}
		}
	}

	return true
}
