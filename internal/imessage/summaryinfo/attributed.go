package summaryinfo

import (
	"bytes"
	"encoding/binary"
	"unicode/utf8"

	"howett.net/plist"
)

// AttributedText extracts the plain text string from chat.db's
// attributedBody column. This column uses one of two serialization formats:
//
//   - NSArchiver "streamtyped" — legacy format, header starts with
//     \x04\x0bstreamtyped. The text is embedded as an NSString with a
//     length prefix after the class hierarchy.
//   - NSKeyedArchiver binary plist — starts with "bplist". The text lives
//     at $objects[rootObj["NS.string"]].
//
// macOS Ventura+ / iOS 16+ stopped populating the plain-text "text"
// column for most iMessages; the content lives exclusively here.
// It reports whether the blob was recognized
// and decoded. An empty decoded string is different from a malformed blob.
func AttributedText(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}

	// Try streamtyped format first (most common on modern macOS)
	if bytes.HasPrefix(data, []byte("\x04\x0bstreamtyped")) {
		return extractStreamtypedText(data)
	}

	// Try NSKeyedArchiver binary plist
	if bytes.HasPrefix(data, []byte("bplist")) {
		return extractKeyedArchiverText(data)
	}

	return "", false
}

// extractStreamtypedText extracts text from NSArchiver streamtyped format.
// The format embeds an NSString with the text content. We scan for the
// NSString class marker, read the byte length that follows it, and extract
// exactly that many UTF-8 bytes.
//
// The length after the marker (\x84\x01+) uses typedstream integer encoding:
//   - 0x00-0x7F: the byte itself is the length
//   - 0x81: a 2-byte little-endian length follows
//   - 0x82: a 4-byte little-endian length follows
func extractStreamtypedText(data []byte) (string, bool) {
	marker := []byte("\x84\x01+")
	idx := bytes.Index(data, marker)
	if idx < 0 {
		return "", false
	}
	pos := idx + len(marker)
	if pos >= len(data) {
		return "", false
	}

	var textLen int
	switch b := data[pos]; {
	case b&0x80 == 0:
		textLen = int(b)
		pos++
	case b == 0x81 && len(data)-pos > 2:
		textLen = int(binary.LittleEndian.Uint16(data[pos+1:]))
		pos += 3
	case b == 0x82 && len(data)-pos > 4:
		textLen = int(binary.LittleEndian.Uint32(data[pos+1:]))
		pos += 5
	default:
		return "", false
	}

	if textLen > len(data)-pos {
		return "", false
	}
	text := string(data[pos : pos+textLen])
	if !utf8.ValidString(text) {
		return "", false
	}
	return text, true
}

// extractKeyedArchiverText extracts text from NSKeyedArchiver binary plist.
func extractKeyedArchiverText(data []byte) (string, bool) {
	var archive struct {
		Top     map[string]plist.UID `plist:"$top"`
		Objects []any                `plist:"$objects"`
	}
	if _, err := plist.Unmarshal(data, &archive); err != nil {
		return "", false
	}

	rootUID, ok := archive.Top["root"]
	if !ok || rootUID >= plist.UID(len(archive.Objects)) {
		return "", false
	}

	rootObj, ok := archive.Objects[rootUID].(map[string]any)
	if !ok {
		return "", false
	}

	nsStringUID, ok := rootObj["NS.string"].(plist.UID)
	if !ok {
		return "", false
	}
	if nsStringUID >= plist.UID(len(archive.Objects)) {
		return "", false
	}

	text, ok := archive.Objects[nsStringUID].(string)
	if !ok {
		return "", false
	}
	return text, true
}
