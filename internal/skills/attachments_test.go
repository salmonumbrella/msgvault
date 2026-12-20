package skills

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRender_AttachmentRetrieval(t *testing.T) {
	rendered, err := Render("dev")
	require.NoError(t, err)
	var content string
	for _, sk := range rendered {
		if sk.Name == "msgvault-attachments" {
			content = sk.Content
			break
		}
	}
	require.NotEmpty(t, content)
	assert.Contains(t, content, `printf '%s  %s\n' "$hash" "$file" | shasum -a 256 -c -`)

	normalized := strings.Join(strings.Fields(content), " ")
	for _, fragment := range []string{
		`filename:"invoice.pdf"`,
		`msgvault show-message 12345 --json`,
		`different hashes. Use the hash from the requested message`,
		`keep both message IDs with their respective attachment IDs`,
		`missing hash, report metadata only`,
		`select(.id == 678 and (.url // "") == "")`,
		`.content_hash | select(length > 0 and (startswith("-") | not)) | ascii_downcase`,
		`Leave a conflicting path untouched`,
		`mktemp -d ./invoice.XXXXXXXX`,
		`msgvault export-attachment -o "$file" "$hash"`,
		`On a mismatch or failed check, stop`,
		`msgvault export-attachments 12345 -o ./out`,
		"attachment ID from `get_message` as `attachment_id`",
	} {
		assert.Contains(t, normalized, fragment)
	}
}
