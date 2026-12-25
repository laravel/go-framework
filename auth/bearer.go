package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"math"
	"strings"
)

const (
	base62         = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	idLength       = 11
	secretLength   = 40
	checksumLength = 8
)

func tokenDigest(prefix, secret string) string {
	digest := sha256.Sum256([]byte(prefix + secret))
	return hex.EncodeToString(digest[:])
}

// The checksum lets scanners discard false positives. Only the digest authenticates a token...
func bearerToken(prefix string, id int64, secret string) string {
	var digits [idLength]byte
	n := scramble(uint64(id))
	for i := len(digits) - 1; i >= 0; i-- {
		digits[i] = base62[n%62]
		n /= 62
	}
	body := string(digits[:]) + secret

	return fmt.Sprintf("%s%s%08x", prefix, body, crc32.ChecksumIEEE([]byte(body)))
}

// Read from the right so changing the prefix doesn't invalidate issued tokens...
func parseBearer(value string) (id int64, digest string) {
	start := len(value) - idLength - secretLength - checksumLength
	if start < 0 {
		return 0, ""
	}
	body := value[start : len(value)-checksumLength]
	if value[len(value)-checksumLength:] != fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(body))) {
		return 0, ""
	}

	var n uint64
	for i := range len(body) {
		digit := strings.IndexByte(base62, body[i])
		if digit < 0 {
			return 0, ""
		}
		if i < idLength {
			if n > (math.MaxUint64-uint64(digit))/62 {
				return 0, ""
			}
			n = n*62 + uint64(digit)
		}
	}
	id = int64(unscramble(n))
	if id <= 0 {
		return 0, ""
	}

	return id, tokenDigest(value[:start], body[idLength:])
}

// MurmurHash3's reversible finalizer keeps consecutive IDs from looking alike...
func scramble(n uint64) uint64 {
	n = (n ^ (n >> 33)) * 0xff51afd7ed558ccd
	n = (n ^ (n >> 33)) * 0xc4ceb9fe1a85ec53
	return n ^ (n >> 33)
}

func unscramble(n uint64) uint64 {
	n = (n ^ (n >> 33)) * 0x9cb4b2f8129337db
	n = (n ^ (n >> 33)) * 0x4f74430c22a54005
	return n ^ (n >> 33)
}
