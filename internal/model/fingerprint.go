package model

import (
	"fmt"
	"strconv"
	"strings"
)

// SHA256 is the only hash algorithm accepted in version 1.
const SHA256 = "sha256"

// Fingerprint identifies a file by its content. It is comparable, so it can be
// used as a map key.
type Fingerprint struct {
	Algorithm string
	Hash      string // lower-case hex
	Length    int64
}

// String gives the form used in URLs: {algorithm}-{hash}-{length}.
func (f Fingerprint) String() string {
	return f.Algorithm + "-" + f.Hash + "-" + strconv.FormatInt(f.Length, 10)
}

// ParseFingerprint is strict: each file has exactly one valid fingerprint, so
// upper-case hex, leading zeros and signs are all refused.
func ParseFingerprint(s string) (Fingerprint, error) {
	bad := func(why string) (Fingerprint, error) {
		return Fingerprint{}, fmt.Errorf("%w: fingerprint %q: %s", ErrInvalid, s, why)
	}
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
		return bad("not in the form {algorithm}-{hash}-{length}")
	}
	if parts[0] != SHA256 {
		return bad("algorithm is not accepted; use " + SHA256)
	}
	if len(parts[1]) != 64 {
		return bad("hash is not 64 characters long")
	}
	for _, c := range []byte(parts[1]) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return bad("hash is not lower-case hex")
		}
	}
	n, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != parts[2] {
		return bad("length is not a plain number")
	}
	return Fingerprint{parts[0], parts[1], n}, nil
}
