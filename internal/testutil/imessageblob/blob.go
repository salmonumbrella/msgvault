// Package imessageblob builds synthetic Messages property lists for tests.
package imessageblob

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"howett.net/plist"
)

type OriginalParts map[string]map[string]int
type EditHistory map[string][]map[string]any

func RevisionBlob(t *testing.T, parts OriginalParts, edits any, retracted ...int) []byte {
	t.Helper()
	root := map[string]any{"otr": parts}
	if edits != nil {
		root["ec"] = edits
	}
	if len(retracted) > 0 {
		root["rp"] = retracted
	}
	blob, err := plist.Marshal(root, plist.BinaryFormat)
	require.NoError(t, err)
	return blob
}

// AttributedBody builds a minimal NSKeyedArchiver binary plist blob
// equivalent to an NSAttributedString with the given text.
func AttributedBody(text string) []byte {
	archive := struct {
		Archiver string               `plist:"$archiver"`
		Version  uint64               `plist:"$version"`
		Top      map[string]plist.UID `plist:"$top"`
		Objects  []any                `plist:"$objects"`
	}{
		Archiver: "NSKeyedArchiver",
		Version:  100000,
		Top:      map[string]plist.UID{"root": 1},
		Objects: []any{
			"$null",
			map[string]any{
				"$class":    plist.UID(3),
				"NS.string": plist.UID(2),
			},
			text,
			map[string]any{
				"$classname": "NSAttributedString",
				"$classes":   []string{"NSAttributedString", "NSObject"},
			},
		},
	}
	data, err := plist.Marshal(archive, plist.BinaryFormat)
	if err != nil {
		panic("AttributedBody: " + err.Error())
	}
	return data
}

// StreamtypedPrefix is the NSArchiver header, NSAttributedString class
// hierarchy, and NSString marker that precede the text length in chat.db.
const StreamtypedPrefix = "\x04\x0bstreamtyped\x81\xe8\x03\x84\x01@\x84\x84\x84" +
	"\x12NSAttributedString" +
	"\x00\x84\x84\x08NSObject\x00\x85\x92\x84\x84\x84\x08NSString\x01\x94" +
	"\x84\x01+"

// Streamtyped builds an NSArchiver "streamtyped" blob containing
// an NSAttributedString with the given text. The length uses typedstream
// integer encoding: one byte below 128, else 0x81 with a 2-byte or 0x82 with
// a 4-byte little-endian value. Attribute runs follow the text in real blobs,
// starting with 0x86.
func Streamtyped(text string) []byte {
	buf := []byte(StreamtypedPrefix)
	switch n := len(text); {
	case n < 128:
		buf = append(buf, byte(n))
	case n <= math.MaxUint16:
		buf = append(buf, 0x81)
		buf = binary.LittleEndian.AppendUint16(buf, uint16(n))
	case uint64(n) <= math.MaxUint32:
		buf = append(buf, 0x82)
		buf = binary.LittleEndian.AppendUint32(buf, uint32(n))
	default:
		panic("Streamtyped text exceeds uint32 length")
	}
	buf = append(buf, text...)
	return append(buf, 0x86)
}
