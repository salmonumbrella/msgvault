package importer

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"mime/quotedprintable"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestIngestRawMessage_DeclaredUTF8HTML(t *testing.T) {
	testutil.SkipIfPostgres(t, "SQLite fixtures require SQLite")
	assert := assert.New(t)
	require := require.New(t)

	st := testutil.NewSQLiteTestStore(t)
	require.True(st.FTS5Available(), "body search must exercise the full-text index")
	source, err := st.GetOrCreateSource("mbox", "archive@example.org")
	require.NoError(err)

	// Enough German prose to trigger the erroneous Windows-1252 detection.
	const bodyHTML = "<html><body><p>Sehr geehrte Damen und Herren, ich wende mich wegen der Heizkörper an Sie.</p><div>Dies ist ein Hinweis zur Ablesung. Bitte senden Sie die Angaben im Laufe der kommenden Woche an die Verwaltung.</div><p>Mit freundlichen Grüßen</p></body></html>"
	var encoded bytes.Buffer
	writer := quotedprintable.NewWriter(&encoded)
	_, err = writer.Write([]byte(bodyHTML))
	require.NoError(err)
	require.NoError(writer.Close())
	raw := []byte("From: sender@example.org\r\nTo: recipient@example.org\r\n" +
		"Subject: Meter reading\r\nMessage-ID: <reading@example.org>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + encoded.String())
	digest := sha256.Sum256(raw)
	err = IngestRawMessage(t.Context(), st, source.ID, "archive@example.org", "",
		nil, "reading-1", hex.EncodeToString(digest[:]), raw, time.Time{}, slog.Default(), nil)
	require.NoError(err)

	// The term occurs only in the body, so neither headers nor addresses can match.
	results, total, err := st.SearchMessages("Heizkörper", 0, 10)
	require.NoError(err)
	require.Equal(int64(1), total)
	require.Len(results, 1)
	message, err := st.GetMessage(results[0].ID)
	require.NoError(err)
	assert.Contains(message.Snippet, "Heizkörper")
}

func ingestSignedMail(t *testing.T, fixture string) (*store.Store, []byte) {
	t.Helper()
	testutil.SkipIfPostgres(t, "SQLite fixtures require SQLite")
	require := require.New(t)
	st := testutil.NewSQLiteTestStore(t)
	source, err := st.GetOrCreateSource("mbox", "archive@example.org")
	require.NoError(err)
	data, err := os.ReadFile("../mime/testdata/" + fixture)
	require.NoError(err)
	raw := []byte("From: sender@example.org\r\nSubject: Outer\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: application/pkcs7-mime; name=smime.p7m\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(data))
	digest := sha256.Sum256(raw)
	err = IngestRawMessage(t.Context(), st, source.ID, "archive@example.org", t.TempDir(),
		nil, "signed-1", hex.EncodeToString(digest[:]), raw, time.Time{}, slog.Default(), nil)
	require.NoError(err)
	return st, raw
}

func TestIngestRawMessage_SignedData(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st, raw := ingestSignedMail(t, "streamed.ber")
	require.True(st.FTS5Available())
	results, total, err := st.SearchMessages("kingfisher", 0, 10)
	require.NoError(err)
	require.Equal(int64(1), total)
	require.Len(results, 1)
	msg, err := st.GetMessage(results[0].ID)
	require.NoError(err)
	assert.Equal("Outer", msg.Subject)
	assert.Equal("sender@example.org", msg.FromEmail)
	body, stored, err := st.GetMessageBodyAndRawContext(t.Context(), msg.ID)
	require.NoError(err)
	assert.Contains(body, "The kingfisher returned.")
	assert.Equal(raw, stored)
	files, err := st.MessageMIMEAttachmentsContext(t.Context(), msg.ID)
	require.NoError(err)
	require.Len(files, 2)
	names := map[string]string{}
	for _, file := range files {
		names[file.SourcePartKey] = file.Filename
	}
	assert.Equal(map[string]string{"mime:0": "smime.p7m", "mime:0.2": "note.bin"}, names)
}

func TestIngestRawMessage_SignedInvite(t *testing.T) {
	st, _ := ingestSignedMail(t, "invite.der")
	var count int
	require.NoError(t, st.DB().QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM messages WHERE message_type='calendar_event'").Scan(&count))
	assert.Equal(t, 1, count)
}
