package catalogue

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"time"
)

var idEncoding = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// NewMessageID returns an ID that cannot be guessed, and that sorts roughly by
// time so that logs are easier to follow. Nothing relies on the order.
func NewMessageID(at time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:], uint64(at.UnixMilli())<<16) // 48 bits of time
	rand.Read(b[6:])                                             // 80 bits of chance
	return idEncoding.EncodeToString(b[:])
}
