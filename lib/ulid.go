package lib

import (
	"crypto/rand"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewULID returns a 26-character ULID (48-bit ms timestamp + 80 random bits).
func NewULID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:])
	// 128 bits -> 26 base32 chars (first char holds 3 bits).
	out := make([]byte, 26)
	var acc, nbits uint
	idx := 25
	for i := 15; i >= 0; i-- {
		acc |= uint(b[i]) << nbits
		nbits += 8
		for nbits >= 5 && idx >= 0 {
			out[idx] = crockford[acc&31]
			acc >>= 5
			nbits -= 5
			idx--
		}
	}
	if idx >= 0 {
		out[idx] = crockford[acc&31]
	}
	return string(out)
}

// NewID returns prefix_ULID, e.g. case_01J...
func NewID(prefix string) string { return prefix + "_" + NewULID() }
