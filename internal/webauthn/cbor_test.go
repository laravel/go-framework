package webauthn

import (
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeCBORAcceptsWhatWebAuthnUses(t *testing.T) {
	tests := []struct {
		hex  string
		want any
	}{
		{"00", int64(0)},
		{"17", int64(23)},
		{"1818", int64(24)},
		{"1903e8", int64(1000)},
		{"1a000f4240", int64(1000000)},
		{"1b7fffffffffffffff", int64(1<<63 - 1)},
		{"20", int64(-1)},
		{"3863", int64(-100)},
		{"390100", int64(-257)},
		{"3b7fffffffffffffff", int64(-1 << 63)},
		// Non-canonical integer encodings decode to the same value.
		{"1800", int64(0)},
		{"4401020304", []byte{1, 2, 3, 4}},
		{"40", []byte{}},
		{"646e6f6e65", "none"},
		{"60", ""},
		{"f4", false},
		{"f5", true},
		{"f6", nil},
		{"83010203", []any{int64(1), int64(2), int64(3)}},
		{"a0", cborMap{}},
		{"a201020326", cborMap{int64(1): int64(2), int64(3): int64(-7)}},
		{"a163666d74646e6f6e65", cborMap{"fmt": "none"}},
	}
	for _, test := range tests {
		data, _ := hex.DecodeString(test.hex)
		got, err := decodeCBOR(data)
		if err != nil {
			t.Errorf("decoding %s: %v", test.hex, err)
			continue
		}
		if !reflect.DeepEqual(test.want, got) {
			t.Errorf("decoding %s returned %#v, want %#v", test.hex, got, test.want)
		}
	}
}

func TestDecodeCBORRejectsWhatWebAuthnDoesNotUse(t *testing.T) {
	tests := map[string]struct{ hex, reason string }{
		"empty input":                    {"", "unexpected end"},
		"trailing bytes":                 {"0000", "trailing"},
		"truncated argument":             {"19ff", "unexpected end"},
		"reserved additional info":       {"1c", "reserved"},
		"indefinite byte string":         {"5f4101ff", "indefinite"},
		"indefinite text string":         {"7f6161ff", "indefinite"},
		"indefinite array":               {"9f01ff", "indefinite"},
		"indefinite map":                 {"bf0101ff", "indefinite"},
		"lone break":                     {"ff", "break"},
		"tag":                            {"c240", "tags"},
		"half float":                     {"f93c00", "floating"},
		"single float":                   {"fa3f800000", "floating"},
		"double float":                   {"fb3ff0000000000000", "floating"},
		"undefined":                      {"f7", "simple value 23"},
		"one-byte simple value":          {"f820", "simple value 24"},
		"unassigned simple value":        {"e0", "simple value 0"},
		"uint64 beyond int64":            {"1b8000000000000000", "overflows"},
		"negative beyond int64":          {"3b8000000000000000", "overflows"},
		"byte string longer than input":  {"5a0000ffff00", "exceeds"},
		"huge byte string length":        {"5bffffffffffffffff", "exceeds"},
		"array longer than input":        {"9a0000ffff", "exceeds"},
		"huge array length":              {"9bffffffffffffffff", "exceeds"},
		"map longer than input":          {"ba0000ffff", "exceeds"},
		"invalid UTF-8 text":             {"62c328", "UTF-8"},
		"duplicate integer key":          {"a201010102", "duplicate"},
		"duplicate text key":             {"a2616101616102", "duplicate"},
		"byte string key":                {"a1410101", "keys must be"},
		"array key":                      {"a1800101", "keys must be"},
		"null key":                       {"a1f601", "keys must be"},
		"truncated map value":            {"a10119", "unexpected end"},
		"nested too deeply":              {strings.Repeat("81", maxDepth+1) + "00", "nesting"},
		"maps nested too deeply":         {strings.Repeat("a100", maxDepth+1) + "00", "nesting"},
		"truncated string":               {"6461", "exceeds"},
		"truncated nested array element": {"820119", "unexpected end"},
	}
	for name, test := range tests {
		data, err := hex.DecodeString(test.hex)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		value, err := decodeCBOR(data)
		if !errors.Is(err, errCBOR) || !strings.Contains(err.Error(), test.reason) {
			t.Errorf("%s: decoding %s returned %#v, %v; want an error about %q", name, test.hex, value, err, test.reason)
		}
	}
}

func TestDecodeCBORAllowsMaximumNesting(t *testing.T) {
	data, _ := hex.DecodeString(strings.Repeat("81", maxDepth) + "00")
	if _, err := decodeCBOR(data); err != nil {
		t.Fatalf("decoding %d nested arrays: %v", maxDepth, err)
	}
}

func TestDecodeCBORFirstReturnsTheRest(t *testing.T) {
	value, rest, err := decodeCBORFirst([]byte{0xa1, 0x01, 0x02, 0xaa, 0xbb})
	if err != nil || !reflect.DeepEqual(value, cborMap{int64(1): int64(2)}) || !reflect.DeepEqual(rest, []byte{0xaa, 0xbb}) {
		t.Fatalf("got %v, %x, %v", value, rest, err)
	}
}

func TestDecodedByteStringsDoNotAliasTheInput(t *testing.T) {
	data := []byte{0x41, 0x07}
	value, _ := decodeCBOR(data)
	data[1] = 0
	if value.([]byte)[0] != 0x07 {
		t.Fatal("the decoded byte string changed with its input")
	}
}
