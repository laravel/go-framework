package passkeystest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
)

// A cborMap is encoded with its keys in CTAP2 canonical order (shorter
// encodings first, then bytewise), as authenticators encode them.
type cborMap map[any]any

// encodeCBOR encodes the values authenticators produce: int, int64, []byte,
// string, bool, []any, and cborMap.
func encodeCBOR(value any) []byte {
	var out bytes.Buffer
	writeCBOR(&out, value)

	return out.Bytes()
}

func writeCBOR(out *bytes.Buffer, value any) {
	switch v := value.(type) {
	case int:
		writeCBOR(out, int64(v))
	case int64:
		if v >= 0 {
			writeHead(out, 0, uint64(v))
		} else {
			writeHead(out, 1, uint64(-1-v))
		}
	case []byte:
		writeHead(out, 2, uint64(len(v)))
		out.Write(v)
	case string:
		writeHead(out, 3, uint64(len(v)))
		out.WriteString(v)
	case bool:
		if v {
			out.WriteByte(0xf5)
		} else {
			out.WriteByte(0xf4)
		}
	case []any:
		writeHead(out, 4, uint64(len(v)))
		for _, item := range v {
			writeCBOR(out, item)
		}
	case cborMap:
		type entry struct{ key, value []byte }
		entries := make([]entry, 0, len(v))
		for key, item := range v {
			entries = append(entries, entry{encodeCBOR(key), encodeCBOR(item)})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			if len(a.key) != len(b.key) {
				return len(a.key) - len(b.key)
			}

			return bytes.Compare(a.key, b.key)
		})
		writeHead(out, 5, uint64(len(entries)))
		for _, e := range entries {
			out.Write(e.key)
			out.Write(e.value)
		}
	default:
		panic(fmt.Sprintf("passkeystest: cannot encode %T as CBOR", value))
	}
}

// writeHead writes an initial byte with the shortest argument encoding.
func writeHead(out *bytes.Buffer, major byte, argument uint64) {
	switch {
	case argument < 24:
		out.WriteByte(major<<5 | byte(argument))
	case argument <= 0xff:
		out.Write([]byte{major<<5 | 24, byte(argument)})
	case argument <= 0xffff:
		out.WriteByte(major<<5 | 25)
		out.Write(binary.BigEndian.AppendUint16(nil, uint16(argument)))
	case argument <= 0xffffffff:
		out.WriteByte(major<<5 | 26)
		out.Write(binary.BigEndian.AppendUint32(nil, uint32(argument)))
	default:
		out.WriteByte(major<<5 | 27)
		out.Write(binary.BigEndian.AppendUint64(nil, argument))
	}
}
