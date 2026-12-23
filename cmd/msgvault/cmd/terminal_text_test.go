package cmd

import (
	"bytes"
	"encoding/csv"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
)

func TestSourceTextEscapesTerminalControls(t *testing.T) {
	const controls = "\x1b]52;c;payload\x07\x1b[2J\u009b\t"
	checkText := func(t *testing.T, out string, fields ...string) {
		t.Helper()
		assert.False(t, strings.ContainsAny(out, "\x1b\x07\u009b\t") || strings.Contains(out, "payload"), "terminal controls leaked")
		for _, field := range fields {
			assert.Contains(t, out, field)
		}
	}
	checkJSON := func(t *testing.T, out []byte, count int) {
		t.Helper()
		encoded, err := json.Marshal(controls)
		require.NoError(t, err)
		assert.Equal(t, count, bytes.Count(out, encoded[1:len(encoded)-1]))
	}
	t.Run("show-message", func(t *testing.T) {
		addr := func(role string) []query.Address {
			return []query.Address{{Name: role + controls, Email: role + "@example.org" + controls}}
		}
		msg := &query.MessageDetail{
			SourceMessageID: "source-id" + controls,
			Subject:         "topic" + controls,
			From:            addr("sender"),
			To:              addr("recipient"),
			Cc:              addr("copy"),
			Bcc:             addr("blind"),
			Labels:          []string{"label" + controls},
			BodyText:        "content" + controls,
			Snippet:         "preview" + controls,
			Attachments: []query.AttachmentInfo{
				{Filename: "file" + controls, MimeType: "local-type" + controls,
					Docbank: []store.DocbankAttachmentRef{{Endpoint: "host" + controls, Folder: "/folder" + controls}}},
				{Filename: "link-name" + controls, MimeType: "link-type" + controls, URL: "https://example.org" + controls},
			},
		}
		var buf bytes.Buffer
		require.NoError(t, outputMessageText(&buf, msg))
		// Multiline body text preserves tabs for indentation.
		require.Contains(t, buf.String(), "content\t\n")
		checkText(t, strings.Replace(buf.String(), "content\t", "content", 1), "source-id", "topic", "sender <sender@example.org>",
			"recipient <recipient@example.org>", "copy <copy@example.org>", "blind <blind@example.org>",
			"label", "content", "file (local-type", "host/folder", "link-name (link-type, link) https://example.org")
		buf.Reset()
		require.NoError(t, outputMessageJSON(&buf, msg))
		checkJSON(t, buf.Bytes(), 20)
		msg.BodyText = ""
		buf.Reset()
		require.NoError(t, outputMessageText(&buf, msg))
		checkText(t, buf.String(), "preview")
	})
	t.Run("query", func(t *testing.T) {
		result := &query.QueryResult{Columns: []string{"head" + controls}, Rows: [][]any{{"cell" + controls}}}
		var buf bytes.Buffer
		require.NoError(t, writeQueryResult(&buf, result, "table"))
		assert.Equal(t, "head\n----\ncell\n(1 rows)\n", buf.String())
		buf.Reset()
		require.NoError(t, writeQueryResult(&buf, result, "json"))
		checkJSON(t, buf.Bytes(), 2)
		buf.Reset()
		require.NoError(t, writeQueryResult(&buf, result, "csv"))
		records, err := csv.NewReader(&buf).ReadAll()
		require.NoError(t, err)
		assert.Equal(t, [][]string{{"head" + controls}, {"cell" + controls}}, records)
	})
	t.Run("list-accounts", func(t *testing.T) {
		stats := []accountStats{{Email: "a@example.org" + controls, Type: "provider" + controls,
			DisplayName: "display" + controls,
			Alias:       "nickname" + controls}}
		done := captureStdout(t)
		outputAccountsTable(stats)
		checkText(t, done(), "a@example.org", "provider", "display", "nickname")
		done = captureStdout(t)
		require.NoError(t, outputAccountsJSON(stats))
		checkJSON(t, []byte(done()), 4)
	})
}
