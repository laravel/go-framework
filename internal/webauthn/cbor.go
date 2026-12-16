package webauthn

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// This file holds a minimal, strict decoder for the CBOR (RFC 8949) that
// WebAuthn carries: attestation objects (§6.5), COSE public keys (§6.5.1.1),
// and authenticator extension outputs (§6.5.1). It supports only what those
// structures use:
//
//   - unsigned and negative integers that fit in an int64 (major types 0, 1)
//   - byte strings and UTF-8 text strings (major types 2, 3)
//   - arrays and maps (major types 4, 5)
//   - false, true, and null (major type 7)
//
// It rejects everything else, including tags, floating point numbers,
// indefinite lengths, undefined, and unassigned simple values. Maps may only
// have integer or text keys, and a key may not appear twice. Containers may
// nest at most maxDepth deep, and lengths may never exceed the bytes left in
// the input, so a hostile length cannot make the decoder allocate more memory
// than the input's size.
//
// The decoder does not insist on CTAP2's canonical form (shortest integer
// encodings and sorted map keys), because the WebAuthn client re-encodes
// nothing and real authenticators have shipped non-canonical encodings. None
// of the values this package reads depends on the form of its encoding.

// maxDepth bounds how deeply arrays and maps may nest. The deepest structure
// WebAuthn needs is an attestation object holding a map (the statement) of
// arrays (such as x5c), which is three levels.
const maxDepth = 8

// errCBOR is the error every malformed CBOR input wraps.
var errCBOR = errors.New("malformed CBOR")

// cborMap is a decoded CBOR map. Its keys are int64 or string.
type cborMap map[any]any

// decodeCBOR decodes data, which must hold exactly one CBOR data item.
func decodeCBOR(data []byte) (any, error) {
	value, rest, err := decodeCBORFirst(data)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: %d trailing bytes", errCBOR, len(rest))
	}

	return value, nil
}

// decodeCBORFirst decodes the CBOR data item at the start of data and returns
// it with the bytes that follow it. Authenticator data embeds the credential
// public key followed by the extensions, without a length prefix for either
// (§6.1), so the parser needs to know where each one ends.
func decodeCBORFirst(data []byte) (any, []byte, error) {
	d := decoder{data: data}
	value, err := d.item(0)
	if err != nil {
		return nil, nil, err
	}

	return value, d.data[d.offset:], nil
}

type decoder struct {
	data   []byte
	offset int
}

func (d *decoder) fail(format string, args ...any) error {
	return fmt.Errorf("%w at byte %d: %s", errCBOR, d.offset, fmt.Sprintf(format, args...))
}

// remaining returns how many bytes of input are left.
func (d *decoder) remaining() uint64 {
	return uint64(len(d.data) - d.offset)
}

// item decodes one data item at the given container depth.
func (d *decoder) item(depth int) (any, error) {
	if d.remaining() == 0 {
		return nil, d.fail("unexpected end of input")
	}
	initial := d.data[d.offset]
	major, info := initial>>5, initial&0x1f
	d.offset++

	if major == 7 {
		return d.simple(info)
	}

	argument, err := d.argument(info)
	if err != nil {
		return nil, err
	}

	switch major {
	case 0:
		if argument > math.MaxInt64 {
			return nil, d.fail("unsigned integer %d overflows int64", argument)
		}

		return int64(argument), nil
	case 1:
		// A negative integer encodes -1 - argument.
		if argument > math.MaxInt64 {
			return nil, d.fail("negative integer -1-%d overflows int64", argument)
		}

		return -1 - int64(argument), nil
	case 2:
		return d.bytes(argument)
	case 3:
		text, err := d.bytes(argument)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(text) {
			return nil, d.fail("text string is not valid UTF-8")
		}

		return string(text), nil
	case 4:
		return d.array(argument, depth+1)
	case 5:
		return d.mapping(argument, depth+1)
	default:
		return nil, d.fail("tags (major type 6) are not supported")
	}
}

// argument reads the argument that follows an initial byte with additional
// information info (RFC 8949 §3).
func (d *decoder) argument(info byte) (uint64, error) {
	var size uint64
	switch {
	case info < 24:
		return uint64(info), nil
	case info == 24:
		size = 1
	case info == 25:
		size = 2
	case info == 26:
		size = 4
	case info == 27:
		size = 8
	case info == 31:
		return 0, d.fail("indefinite lengths are not supported")
	default:
		return 0, d.fail("reserved additional information %d", info)
	}
	if d.remaining() < size {
		return 0, d.fail("unexpected end of input")
	}
	field := d.data[d.offset : d.offset+int(size)]
	d.offset += int(size)

	switch size {
	case 1:
		return uint64(field[0]), nil
	case 2:
		return uint64(binary.BigEndian.Uint16(field)), nil
	case 4:
		return uint64(binary.BigEndian.Uint32(field)), nil
	default:
		return binary.BigEndian.Uint64(field), nil
	}
}

// simple decodes a major type 7 item. Only false, true, and null are
// accepted, encoded in the initial byte.
func (d *decoder) simple(info byte) (any, error) {
	switch info {
	case 20:
		return false, nil
	case 21:
		return true, nil
	case 22:
		return nil, nil
	case 25, 26, 27:
		return nil, d.fail("floating point numbers are not supported")
	case 31:
		return nil, d.fail("unexpected break")
	default:
		return nil, d.fail("simple value %d is not supported", info)
	}
}

// bytes returns the next length bytes, copied so the decoded value does not
// alias the input.
func (d *decoder) bytes(length uint64) ([]byte, error) {
	if length > d.remaining() {
		return nil, d.fail("string length %d exceeds the %d bytes left", length, d.remaining())
	}
	out := make([]byte, length)
	copy(out, d.data[d.offset:])
	d.offset += int(length)

	return out, nil
}

func (d *decoder) array(length uint64, depth int) ([]any, error) {
	if depth > maxDepth {
		return nil, d.fail("nesting exceeds %d levels", maxDepth)
	}
	// Every item takes at least one byte, so a length beyond the input is
	// malformed. Checking it first bounds the allocation below.
	if length > d.remaining() {
		return nil, d.fail("array length %d exceeds the %d bytes left", length, d.remaining())
	}
	items := make([]any, 0, length)
	for range length {
		item, err := d.item(depth)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	return items, nil
}

func (d *decoder) mapping(length uint64, depth int) (cborMap, error) {
	if depth > maxDepth {
		return nil, d.fail("nesting exceeds %d levels", maxDepth)
	}
	// Every entry takes at least two bytes.
	if length > d.remaining()/2 {
		return nil, d.fail("map length %d exceeds the %d bytes left", length, d.remaining())
	}
	entries := make(cborMap, length)
	for range length {
		key, err := d.item(depth)
		if err != nil {
			return nil, err
		}
		switch key.(type) {
		case int64, string:
		default:
			return nil, d.fail("map keys must be integers or text strings, not %T", key)
		}
		if _, duplicate := entries[key]; duplicate {
			return nil, d.fail("duplicate map key %v", key)
		}
		value, err := d.item(depth)
		if err != nil {
			return nil, err
		}
		entries[key] = value
	}

	return entries, nil
}
