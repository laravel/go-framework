package str

import (
	"crypto/rand"
	"encoding/binary"
	"sync"
	"time"
	"uuid"
)

const (
	letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digits  = "0123456789"
	symbols = `~!#$%^&*()-_.,<>?/\{}[]|:;`
)

// Random returns a cryptographically random string of n ASCII letters and
// digits, suitable for tokens and secrets:
//
//	token := str.Random(40)
//
// Random reads from [crypto/rand]. If n is zero or negative, it returns an
// empty string.
func Random(n int) string {
	alphabet := letters + digits
	b := make([]byte, max(n, 0))
	for i := range b {
		b[i] = alphabet[below(len(alphabet))]
	}

	return string(b)
}

// Password returns a cryptographically random password of n characters drawn
// from ASCII letters, digits, and symbols. When n is 3 or more, the result is
// guaranteed to include at least one character from each group.
func Password(n int) string {
	pools := []string{letters, digits, symbols}
	shuffle(pools)
	b := make([]byte, 0, max(n, 0))
	for _, pool := range pools[:min(max(n, 0), len(pools))] {
		b = append(b, pool[below(len(pool))])
	}
	all := letters + digits + symbols
	for len(b) < n {
		b = append(b, all[below(len(all))])
	}
	shuffle(b)

	return string(b)
}

// UUID generates a random version 4 UUID string, such as
// "1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed".
func UUID() string {
	return uuid.NewV4().String()
}

// UUID7 generates a version 7 UUID. Values generated in the same process
// sort in creation order unless the system clock moves backwards.
func UUID7() string {
	return uuid.NewV7().String()
}

// crockford is the base-32 alphabet used by ULIDs, omitting I, L, O, and U.
const crockford = "0123456789abcdefghjkmnpqrstvwxyz"

var lastULID struct {
	mu     sync.Mutex
	hi, lo uint64
}

// ULID generates a 26-character lowercase Universally Unique Lexicographically
// Sortable Identifier such as "01arz3ndektsv4rrffq69g5fav". Within the same
// millisecond, each call in the same process increments the 80-bit random suffix
// so values sort in creation order.
func ULID() string {
	var seed [10]byte
	rand.Read(seed[:])
	ms := uint64(time.Now().UnixMilli())

	lastULID.mu.Lock()
	if ms > lastULID.hi>>16 {
		lastULID.hi = ms<<16 | uint64(binary.BigEndian.Uint16(seed[:2]))
		lastULID.lo = binary.BigEndian.Uint64(seed[2:])
	} else {
		lastULID.lo++
		if lastULID.lo == 0 {
			lastULID.hi++
		}
	}
	hi, lo := lastULID.hi, lastULID.lo
	lastULID.mu.Unlock()

	var id [26]byte
	for i := 25; i >= 0; i-- {
		id[i] = crockford[lo&31]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}

	return string(id[:])
}

// below returns a random number from 0 to n-1, each as likely as the others.
func below(n int) int {
	bound := uint64(n)
	limit := -bound % bound
	var b [8]byte
	for {
		rand.Read(b[:])
		if r := binary.BigEndian.Uint64(b[:]); r >= limit {
			return int(r % bound)
		}
	}
}

func shuffle[T any](items []T) {
	for i := len(items) - 1; i > 0; i-- {
		j := below(i + 1)
		items[i], items[j] = items[j], items[i]
	}
}
