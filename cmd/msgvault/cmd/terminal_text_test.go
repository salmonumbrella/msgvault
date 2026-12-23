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
		assert.False(t, strings.ContainsAny(out, "\x1b\x07\u009b") || strings.Contains(out, "payload"), "terminal controls leaked")
		for _, field := range fields {
			assert.Contains(t, out, field)
		}
	}
	t.Run("show-message", func(t *testing.T) {
		addr := func(role string) []query.Address {
			return []query.Address{{Name: role + controls, Email: role + "@example.org" + controls}}
		}
		msg := &query.MessageDetail{
			SourceMessageID: "source-id" + controls,
			Subject:         "Invoice" + controls + "March",
			From:            addr("sender"),
			To:              append([]query.Address{{Name: "first\x1b]payload", Email: "first@example.org"}}, addr("recipient")...),
			Cc:              addr("copy"),
			Bcc:             addr("blind"),
			Labels:          []string{"first\x1b]payload", "label" + controls},
			BodyText:        "content" + controls,
			Snippet:         "preview" + controls,
			Attachments: []query.AttachmentInfo{
				{Filename: "file" + controls, MimeType: "local-type" + controls,
					Docbank: []store.DocbankAttachmentRef{
						{Endpoint: "host" + controls, Folder: "/folder" + controls},
						{Endpoint: "open\x1b]payload", Folder: "/kept"},
					}},
				{Filename: "link-name" + controls, MimeType: "link-type" + controls, URL: "https://example.org" + controls},
			},
		}
		var buf bytes.Buffer
		require.NoError(t, outputMessageText(&buf, msg))
		checkText(t, buf.String(), "source-id\t", "Invoice\tMarch", "sender\t <sender@example.org\t>",
			"first <first@example.org>, recipient\t <recipient@example.org\t>", "copy\t <copy@example.org\t>", "blind\t <blind@example.org\t>",
			"first, label\t", "content\t\n", "file\t (local-type\t", "host\t/folder\t", "(open/kept)", "link-name\t (link-type\t, link) https://example.org\t")
		buf.Reset()
		require.NoError(t, outputMessageJSON(&buf, msg))
		var got query.MessageDetail
		require.NoError(t, json.Unmarshal(buf.Bytes(), &got, json.MatchCaseInsensitiveNames(true)))
		assert.Equal(t, *msg, got)
		msg.BodyText = ""
		buf.Reset()
		require.NoError(t, outputMessageText(&buf, msg))
		checkText(t, buf.String(), "preview\t")
	})
	t.Run("query", func(t *testing.T) {
		result := &query.QueryResult{Columns: []string{"head  x" + controls}, Rows: [][]any{{"cell  y" + controls}}}
		var buf bytes.Buffer
		require.NoError(t, writeQueryResult(&buf, result, "table"))
		assert.Equal(t, "head  x\t\n--------\ncell  y\t\n(1 rows)\n", buf.String())
		buf.Reset()
		require.NoError(t, writeQueryResult(&buf, result, "json"))
		var got query.QueryResult
		require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
		assert.Equal(t, result.Columns, got.Columns)
		assert.Equal(t, result.Rows, got.Rows)
		buf.Reset()
		require.NoError(t, writeQueryResult(&buf, result, "csv"))
		records, err := csv.NewReader(&buf).ReadAll()
		require.NoError(t, err)
		assert.Equal(t, [][]string{{"head  x" + controls}, {"cell  y" + controls}}, records)
	})
	t.Run("list-accounts", func(t *testing.T) {
		stats := []accountStats{{Email: "a@example.org  x" + controls, Type: "provider  x" + controls,
			DisplayName: "display  x" + controls,
			Alias:       "nickname  x" + controls}}
		done := captureStdout(t)
		outputAccountsTable(stats)
		out := done()
		assert.Equal(t, "ID  ACCOUNT            TYPE          DISPLAY NAME  MESSAGES  LAST SYNC  ALIAS         STATE\n"+
			"0   a@example.org  x   provider  x   display  x    0         -          nickname  x   active\n", out)
		checkText(t, out, "a@example.org  x", "provider  x", "display  x", "nickname  x")
		done = captureStdout(t)
		require.NoError(t, outputAccountsJSON(stats))
		var got []accountStats
		require.NoError(t, json.Unmarshal([]byte(done()), &got, json.MatchCaseInsensitiveNames(true)))
		require.Len(t, got, 1)
		assert.Equal(t, stats[0].Email, got[0].Email)
		assert.Equal(t, stats[0].Type, got[0].Type)
		assert.Equal(t, stats[0].DisplayName, got[0].DisplayName)
		assert.Equal(t, stats[0].Alias, got[0].Alias)
	})
}
