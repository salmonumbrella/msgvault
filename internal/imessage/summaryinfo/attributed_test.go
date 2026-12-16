package summaryinfo

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/msgvault/internal/testutil/imessageblob"
)

func TestAttributedText(t *testing.T) {
	// Build a test string > 127 bytes to exercise multi-byte length encoding.
	longText := "This message is longer than one hundred and twenty-seven bytes " +
		"to exercise the multi-byte length encoding path in streamtyped format parsing. " +
		"Extra padding here."
	text146 := strings.Repeat("Synthetic ", 14) + "sample"
	accented300 := strings.Repeat("é", 150)
	text70000 := strings.Repeat("Synthetic ", 7000)

	tests := []struct {
		name        string
		input       []byte
		want        string
		wantDecoded bool
	}{
		{"nil blob", nil, "", false},
		{"empty blob", []byte{}, "", false},
		{"invalid plist", []byte("not a plist"), "", false},
		{"plain ASCII message", imessageblob.AttributedBody("Hello from iMessage"), "Hello from iMessage", true},
		{"unicode and emoji", imessageblob.AttributedBody("Hey! \xf0\x9f\x98\x8a"), "Hey! \xf0\x9f\x98\x8a", true},
		{"multiline", imessageblob.AttributedBody("Line one\nLine two"), "Line one\nLine two", true},
		{"streamtyped short", imessageblob.Streamtyped("Hello world"), "Hello world", true},
		{"streamtyped long", imessageblob.Streamtyped("This is a longer message that tests multi-byte length encoding and should work correctly"), "This is a longer message that tests multi-byte length encoding and should work correctly", true},
		{"streamtyped multi-byte length >127", imessageblob.Streamtyped(longText), longText, true},
		// 0x81 0x92 0x00 is the 146-byte length prefix seen in a real chat.db blob.
		{"streamtyped 146-byte length", []byte(imessageblob.StreamtypedPrefix + "\x81\x92\x00" + text146 + "\x86"), text146, true},
		// 0x012c is 300; the old parser read only the low byte and kept 44 bytes.
		{"streamtyped 300-byte non-ASCII", []byte(imessageblob.StreamtypedPrefix + "\x81\x2c\x01" + accented300 + "\x86"), accented300, true},
		// 0x011170 is 70000.
		{"streamtyped 4-byte length", []byte(imessageblob.StreamtypedPrefix + "\x82\x70\x11\x01\x00" + text70000 + "\x86"), text70000, true},
		{name: "unsupported blob", input: []byte("not an attributed body")},
		{name: "empty keyed archive", input: imessageblob.AttributedBody(""), wantDecoded: true},
		{name: "empty streamtyped archive", input: imessageblob.Streamtyped(""), wantDecoded: true},
		{name: "streamtyped length past end", input: []byte(imessageblob.StreamtypedPrefix + "\x81\x2c\x01" + "short")},
		{name: "streamtyped unknown length tag", input: []byte(imessageblob.StreamtypedPrefix + "\x83\x05" + "hello")},
		{name: "decoded text", input: imessageblob.AttributedBody("Synthetic text"), want: "Synthetic text", wantDecoded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, decoded := AttributedText(tt.input)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantDecoded, decoded)
		})
	}
}
