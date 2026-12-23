package cmd

import (
	"bytes"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestMacOSCallsToRemoteArchive(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	const key = "synthetic-owner-key"
	server := httptest.NewServer(newMessageImportE2EServer(st, key).Router())
	defer server.Close()
	client, err := daemonclient.New(daemonclient.Config{URL: server.URL, APIKey: key, AllowInsecure: true})
	require.NoError(err)
	path := filepath.Join(t.TempDir(), "calls.db")
	db, err := sql.Open("sqlite3", path)
	require.NoError(err)
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(t.Context(), `PRAGMA journal_mode=WAL;
CREATE TABLE ZCALLRECORD(ZUNIQUE_ID,ZDATE TIMESTAMP,ZADDRESS,ZORIGINATED,ZDURATION,ZANSWERED);
INSERT INTO ZCALLRECORD VALUES ('a',700000000,'peer@example.com',1,75,0),('b',700000001,'peer@example.com',0,0,0)`)
	require.NoError(err)
	require.FileExists(path + "-wal")
	run := func(want string) {
		var out bytes.Buffer
		require.NoError(importMacOSCalls(t.Context(), client, path, "user@example.com", &out, &out))
		assert.Contains(out.String(), want)
	}
	run("2 created")
	assert.Contains(query.KnownMessageTypes, "macos_call")
	ids, _, err := st.SearchMessageIDsQueryContext(t.Context(), search.Parse("message_type:macos_call"), 10)
	require.NoError(err)
	require.Len(ids, 2)
	check := func(key, from, to string) int64 {
		var id int64
		var sender, recipient string
		require.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind(`SELECT m.id, p.email_address, r.email_address
FROM messages m
JOIN participants p ON p.id=m.sender_id
JOIN message_recipients r ON r.message_id=m.id
WHERE r.recipient_type='to' AND m.source_message_id=?`), key).Scan(&id, &sender, &recipient))
		assert.Equal(from, sender)
		assert.Equal(to, recipient)
		return id
	}
	id := check("a", "user@example.com", "peer@example.com")
	check("b", "peer@example.com", "user@example.com")
	sentinel := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind("UPDATE messages SET last_modified=? WHERE id=?"), sentinel, id)
	require.NoError(err)
	run("2 already archived")
	var modified time.Time
	require.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind("SELECT last_modified FROM messages WHERE id=?"), id).Scan(&modified))
	assert.True(modified.Equal(sentinel))
	_, err = db.ExecContext(t.Context(), "UPDATE ZCALLRECORD SET ZDURATION=123 WHERE ZUNIQUE_ID='a'")
	require.NoError(err)
	run("2 already archived")
	assert.Equal(id, check("a", "user@example.com", "peer@example.com"))
	var metadata string
	require.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind("SELECT metadata FROM messages WHERE id=?"), id).Scan(&metadata))
	assert.Contains(metadata, "call_connected_seconds")
	assert.Contains(metadata, "123")
	_, err = db.ExecContext(t.Context(), `INSERT INTO ZCALLRECORD VALUES ('private','bad',NULL,NULL,NULL,NULL),('c',1,NULL,NULL,NULL,NULL)`)
	require.NoError(err)
	var out bytes.Buffer
	err = importMacOSCalls(t.Context(), client, path, "user@example.com", &out, &out)
	require.ErrorContains(err, "skipped 1")
	assert.Contains(out.String(), "row 3: invalid ZDATE")
	assert.NotContains(out.String(), "private")
	assert.Contains(out.String(), "1 created")

	var sent int
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent++
		if sent > 2 {
			_, _ = io.WriteString(w, "{}")
			return
		}
		if sent == 2 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		server.Config.Handler.ServeHTTP(w, r)
	}))
	defer failing.Close()
	client, err = daemonclient.New(daemonclient.Config{URL: failing.URL, APIKey: key, AllowInsecure: true})
	require.NoError(err)
	out.Reset()
	var stderr bytes.Buffer
	require.Error(importMacOSCalls(t.Context(), client, path, "user@example.com", &out, &stderr))
	assert.Contains(stderr.String(), "Importing 3 calls...\n")
	assert.Equal("0 created, 1 already archived\n", out.String())

	out.Reset()
	require.Error(importMacOSCalls(t.Context(), client, path, "user@example.com", &out, io.Discard))
	assert.Equal("0 created, 0 already archived\n", out.String())
}

func TestMacOSCallsInputErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	err := importMacOSCalls(t.Context(), nil, path, "user@example.com", io.Discard, io.Discard)
	require.Error(t, err)
	cmd, args, findErr := rootCmd.Find([]string{"calls", "import-macos"})
	require.NoError(t, findErr)
	require.Empty(t, args)
	require.Equal(t, "msgvault calls import-macos", cmd.CommandPath())
	got := classifyCLIError(cmd, err)
	assert.Equal(t, "file_not_found", got.Code)
	assert.Empty(t, got.Hint)

	for _, tc := range []struct{ email, path, want string }{
		{"user@example.com", "", "--db-path"},
		{"bad", path, "account-email"},
	} {
		cmd := newImportMacOSCallsCmd()
		require.NoError(t, cmd.ParseFlags([]string{"--account-email", tc.email, "--db-path", tc.path}))
		err := cmd.RunE(cmd, nil)
		require.ErrorContains(t, err, tc.want)
		assert.Equal(t, 3, ExitCode(err))
	}

	t.Run("permission denied", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0700)) })
		path := filepath.Join(dir, "calls.db")
		if _, err := os.Stat(path); !os.IsPermission(err) {
			t.Skip("directory permissions not enforced")
		}
		err := importMacOSCalls(t.Context(), nil, path, "user@example.com", io.Discard, io.Discard)
		require.ErrorContains(t, err, "Full Disk Access")
		assert.Equal(t, 7, ExitCode(err))
	})
}
