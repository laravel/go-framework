package wayfinder

import (
	"encoding/hex"

	"github.com/zeebo/xxh3"
)

// xxh128 returns the hex digest that PHP's hash('xxh128', key) returns, which
// PHP Wayfinder appends to names that would otherwise collide.
func xxh128(key string) string {
	sum := xxh3.HashString128(key).Bytes()

	return hex.EncodeToString(sum[:])
}
