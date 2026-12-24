package mime

import (
	"bytes"
	"fmt"
	stdmime "mime"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jhillyerd/enmime/v2"
	"github.com/jhillyerd/enmime/v2/mediatype"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/charmap"
)

// Windows mail often uses the printable Windows-1252 bytes in the C1 range
// even when it declares Latin-1 or ASCII.
func mailCharset(label string) string {
	if _, name := charset.Lookup(label); name == "windows-1252" || strings.EqualFold(label, "iso8859_1") {
		return "windows-1252"
	}
	return label
}

// Only an @ after the closing ?= marks a word as part of a local-part.
var encodedWordWithAddressSuffix = regexp.MustCompile(encodedWord.String() + `(?:(?:\\.|[^"\\<>])*"@|(?:` + localPartChar + `|[^\x00-\x7f])*@)?`)

// normalizeEncodedWords rewrites legacy charset labels before header decoding.
// Go's WordDecoder handles ISO-8859-1 and US-ASCII before consulting
// CharsetReader, so change the label while the word is still encoded.
func normalizeEncodedWords(value string, address bool) string {
	if !strings.Contains(value, "=?") {
		return value
	}
	if address {
		return encodedWordWithAddressSuffix.ReplaceAllStringFunc(value, normalizeEncodedWord)
	}
	return encodedWord.ReplaceAllStringFunc(value, normalizeEncodedWord)
}

func normalizeEncodedWord(word string) string {
	label, rest, _ := strings.Cut(word[2:], "?")
	if _, err := new(stdmime.WordDecoder).Decode("=?utf-8?" + rest); err != nil {
		return word
	}
	return "=?" + mailCharset(label) + "?" + rest
}

// Correct C1 controls after decoding so text attachments keep their archived bytes.
func correctLatin1Bodies(root *enmime.Part) {
	for _, part := range root.BreadthMatchAll(func(part *enmime.Part) bool {
		return isBodyPart(part) && mailCharset(part.Charset) == "windows-1252" && utf8.Valid(part.Content)
	}) {
		part.Content = bytes.Map(func(r rune) rune {
			if r >= 0x80 && r <= 0x9f {
				if decoded := charmap.Windows1252.DecodeByte(byte(r)); decoded != utf8.RuneError {
					return decoded
				}
			}
			return r
		}, part.Content)
	}
}

var declaredCharsetParser = enmime.NewParser(
	enmime.SetCustomParseMediaType(parseMediaTypeLenient),
	enmime.DisableCharacterDetection(true),
	enmime.SetReadPartErrorPolicy(func(*enmime.Part, error) bool { return true }),
)

// restoreDeclaredUTF8 keeps valid UTF-8 content when charset detection prefers
// a legacy encoding. Detection still recovers parts with incorrect declarations.
func restoreDeclaredUTF8(raw []byte, root *enmime.Part) {
	candidates := root.BreadthMatchAll(func(part *enmime.Part) bool {
		return isUTF8Charset(part.OrigCharset) && !isUTF8Charset(part.Charset)
	})
	if len(candidates) == 0 {
		return
	}

	// Reparse only actual overrides, retaining enmime's transport decoding. Reverse
	// transcoding could not recover original bytes lost by a legacy charset decoder.
	declared, err := declaredCharsetParser.ReadParts(bytes.NewReader(raw))
	if err != nil {
		return
	}
	byID := make(map[string]*enmime.Part)
	for _, part := range declared.BreadthMatchAll(func(*enmime.Part) bool { return true }) {
		byID[part.PartID] = part
	}
	for _, part := range candidates {
		source := byID[part.PartID]
		if source == nil || !utf8.Valid(source.Content) {
			continue
		}
		part.Content = source.Content
	}
}

func isUTF8Charset(label string) bool {
	switch strings.ToLower(label) {
	case "utf-8", "utf8", "unicode-1-1-utf-8", "utf8mb4":
		return true
	default:
		return false
	}
}

// Skip quoted strings so a semicolon inside an ordinary filename can't start a parameter.
var extendedName = regexp.MustCompile(`(?i)"(?:[^"\\]|\\.)*"|;\s*(filename|name)\*(?:0\*)?\s*=\s*"?([^'";\s]+)'[^'";]*'`)

var extendedSegment = regexp.MustCompile(`(?i)"(?:[^"\\]|\\.)*"|;\s*(?:filename|name)\*[0-9]*\*?\s*=\s*(?:"(?:[^"\\]|\\.)*"|[^;"]*)`)

// Use the body charset table without calling our media type parser recursively.
var attachmentNameParser = enmime.NewParser(enmime.DisableCharacterDetection(true))

func parseAttachmentMediaType(value string) (string, map[string]string, []string, error) {
	kind, params, invalid, err := mediatype.Parse(normalizeEncodedWords(value, false))
	if err != nil {
		return kind, params, invalid, fmt.Errorf("parse attachment parameters: %w", err)
	}
	return kind, params, invalid, nil
}

func parseAttachmentParams(value string) (string, map[string]string, []string, error) {
	kind, fallback, invalid, err := parseAttachmentMediaType(value)
	if !strings.Contains(value, "*") {
		return kind, fallback, invalid, err
	}

	// Go's MIME parser joins and unescapes RFC 2231 segments but drops the
	// first segment for unsupported charsets. It returns UTF-8 bytes verbatim,
	// so use that path to assemble the bytes before decoding them once. A leading
	// NUL distinguishes assembled bytes from an ordinary parameter it fell back to.
	original := value
	var encodings map[string]string
	value = extendedName.ReplaceAllStringFunc(value, func(match string) string {
		if match[0] != ';' {
			return match
		}
		m := extendedName.FindStringSubmatchIndex(match)
		label := match[m[4]:m[5]]
		key := strings.ToLower(match[m[2]:m[3]])
		if encodings == nil {
			encodings = make(map[string]string)
		}
		if _, seen := encodings[key]; seen {
			return match
		}
		encodings[key] = label
		if strings.EqualFold(label, "utf-8") || strings.EqualFold(label, "us-ascii") {
			return match
		}
		return match[:m[4]] + "utf-8''%00"
	})
	if value == original {
		return kind, fallback, invalid, err
	}
	// For a split name, Go's fallback can be only its later segments. Read the
	// ordinary parameter separately so that it's the complete name the sender wrote.
	_, ordinary, _, ordinaryErr := parseAttachmentMediaType(extendedSegment.ReplaceAllStringFunc(original, func(match string) string {
		if match[0] != ';' {
			return match
		}
		return ""
	}))
	if ordinaryErr != nil {
		ordinary = nil
	}
	kind, params, invalid, err := parseAttachmentMediaType(value)
	for key, label := range encodings {
		if strings.EqualFold(label, "utf-8") || strings.EqualFold(label, "us-ascii") {
			continue
		}
		plain, hasPlain := ordinary[key]
		if raw, ok := strings.CutPrefix(params[key], "\x00"); ok {
			part, readErr := attachmentNameParser.ReadParts(strings.NewReader("Content-Type: text/plain; charset=" + mailCharset(label) + "\r\n\r\n" + raw))
			if readErr == nil && len(part.Errors) == 0 {
				decoded := string(part.Content)
				if decoded != "\uFFFD" && (!hasPlain || !strings.ContainsRune(decoded, utf8.RuneError)) {
					params[key] = decoded
					continue
				}
			}
		}
		if !hasPlain {
			plain, hasPlain = fallback[key]
		}
		if hasPlain {
			params[key] = plain
		} else {
			delete(params, key)
		}
	}
	return kind, params, invalid, err
}
