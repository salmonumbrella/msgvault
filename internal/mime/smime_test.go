package mime

import (
	"bytes"
	"encoding/base64"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/email"
)

// Synthetic fixtures generated with OpenSSL. The short input is a text/plain
// entity containing "Signed text.". The streamed input is multipart/mixed with
// inner From and Subject headers, 180 lines of "A line of signed text.", the
// last sentence below and a note.bin attachment containing "file".
//
// openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=Example -keyout key -out cert
// openssl cms -sign -nodetach -signer cert -inkey key -in short -outform DER -out signed.der
// openssl cms -sign -nodetach -stream -signer cert -inkey key -in inner -outform DER -out streamed.ber
// invite is a text/calendar REQUEST with one VEVENT and summary "Signed meeting".
// openssl cms -sign -nodetach -signer cert -inkey key -in invite -outform DER -out invite.der
// alternative combines "Kingfisher meeting" (text/plain) and invite in multipart/alternative.
// openssl cms -sign -nodetach -signer cert -inkey key -in alternative -outform DER -out alternative.der
// protected is inner prefixed with "Content-Type: message/rfc822" and a blank line.
// openssl cms -sign -nodetach -signer cert -inkey key -in protected -outform DER -out protected.der
// openssl crl2pkcs7 -nocrl -certfile cert -outform DER -out certs.p7c
// printf 'Encrypted text.' | openssl cms -encrypt -aes256 -outform DER -out encrypted.der cert
// Only the generated test messages are needed here.
func TestParseSignedData(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile("testdata/" + name)
		require.NoError(t, err)
		return data
	}
	der := read("signed.der")
	stream := read("streamed.ber")
	padded := append([]byte{0x30, 0x83, 0}, der[2:]...)
	// Wrap the first 4096-byte segment (including its four header bytes)
	// in a constructed OCTET STRING, leaving the next segment at the top level.
	nested := bytes.Replace(stream, []byte{0x04, 0x82, 0x10, 0},
		[]byte{0x24, 0x82, 0x10, 4, 0x04, 0x82, 0x10, 0}, 1)
	// Change the encapsulated content type from id-data to id-signedData.
	nonData := bytes.Replace(der, []byte("\x2a\x86\x48\x86\xf7\x0d\x01\x07\x01"),
		[]byte("\x2a\x86\x48\x86\xf7\x0d\x01\x07\x02"), 1)
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"DER", der, "Signed text."},
		{"padded length", padded, "Signed text."},
		{"nested chunks", nested, "The kingfisher returned."},
		{"legacy", der, "Signed text."},
		{"streamed", stream, "The kingfisher returned."},
		{"protected", read("protected.der"), "The kingfisher returned."},
		{"encrypted", read("encrypted.der"), ""},
		{"certificates", read("certs.p7c"), ""},
		{"non-data", nonData, ""},
		{"truncated", der[:len(der)-1], ""},
		{"unfinished stream", stream[:len(stream)-2], ""},
		{"deep", bytes.Repeat([]byte{0x30, 0x80}, 10000), ""},
		{"attached", der, "Outer body"},
		{"calendar", der, ""},
		{"document", der, ""},
		{"unreadable", bytes.Replace(der, []byte("text/plain"), []byte("multipart/"), 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := "application/pkcs7-mime"
			if tc.name == "legacy" {
				typ = "application/x-pkcs7-mime"
			}
			opts := email.Options{
				ContentType: typ + "; name=smime.p7m",
				Headers:     map[string]string{"Content-Transfer-Encoding": "base64"},
				Body:        base64.StdEncoding.EncodeToString(tc.data),
			}
			if tc.name == "attached" || tc.name == "document" || tc.name == "calendar" {
				part, name := "text/plain\r\n\r\nOuter body", "smime.p7m"
				switch tc.name {
				case "document":
					part, name = "text/plain\r\n\r\n", "document.p7m"
				case "calendar":
					part = "text/calendar\r\n\r\nBEGIN:VCALENDAR\r\nEND:VCALENDAR"
				}
				opts = email.Options{
					ContentType: "multipart/mixed; boundary=b",
					Body: "--b\r\nContent-Type: " + part + "\r\n--b\r\nContent-Type: " + typ + "; name=" + name +
						"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + opts.Body + "\r\n--b--\r\n",
				}
			}
			msg, err := Parse(email.MakeRaw(opts))
			require.NoError(t, err)
			if tc.name == "calendar" {
				assert.True(t, msg.HasCalendarPart)
				assert.Len(t, msg.CalendarParts, 1)
			}
			if tc.name == "unreadable" {
				assert.True(t, msg.Incomplete)
			}
			if tc.want == "" {
				assert.Empty(t, msg.BodyText)
			} else {
				assert.Contains(t, msg.BodyText, tc.want)
			}
			require.NotEmpty(t, msg.Attachments)
			assert.Equal(t, tc.data, msg.Attachments[0].Content)
			if tc.name == "protected" {
				require.Len(t, msg.Attachments, 2)
				assert.Equal(t, "note.bin", msg.Attachments[1].Filename)
			}
		})
	}
}
