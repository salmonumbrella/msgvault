// Package fielddigest hashes length-prefixed byte strings under a domain tag.
package fielddigest

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
)

// Sum returns a stable hex digest. Change the domain when changing the fields.
func Sum(domain string, fields ...string) string {
	hash := sha256.New()
	for _, field := range append([]string{domain}, fields...) {
		// A hash never fails to write.
		_, _ = io.WriteString(hash, strconv.Itoa(len(field))+":"+field)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
