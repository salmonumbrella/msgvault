package testutil

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3" // Register the SQLite driver for synthetic fixtures.
	"github.com/stretchr/testify/require"
)

// WhatsAppAppleFixtureSchema is the ChatStorage.sqlite subset the Apple importer reads.
const WhatsAppAppleFixtureSchema = `
		CREATE TABLE ZWACHATSESSION (
			Z_PK INTEGER PRIMARY KEY,
			ZCONTACTJID TEXT,
			ZPARTNERNAME TEXT,
			ZSESSIONTYPE INTEGER,
			ZLASTMESSAGEDATE TIMESTAMP
		);
		CREATE TABLE ZWAGROUPMEMBER (
			Z_PK INTEGER PRIMARY KEY,
			ZCHATSESSION INTEGER,
			ZMEMBERJID TEXT,
			ZCONTACTNAME TEXT,
			ZFIRSTNAME TEXT,
			ZISADMIN INTEGER
		);
		CREATE TABLE ZWAMESSAGE (
			Z_PK INTEGER PRIMARY KEY,
			ZCHATSESSION INTEGER,
			ZGROUPMEMBER INTEGER,
			ZSTANZAID TEXT,
			ZISFROMME INTEGER,
			ZMESSAGEDATE TIMESTAMP,
			ZTEXT TEXT,
			ZMESSAGETYPE INTEGER,
			ZFROMJID TEXT
		);
`

// NewWhatsAppAppleChatStorage creates a synthetic ChatStorage.sqlite in a fresh directory.
func NewWhatsAppAppleChatStorage(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ChatStorage.sqlite")
	ExecSQLite(t, path, WhatsAppAppleFixtureSchema+`
		INSERT INTO ZWACHATSESSION VALUES
			(1, '15555550101@s.whatsapp.net', 'Alice Test', 0, 700000002),
			(2, '120363000000000000@g.us', 'Test Group', 1, 700000010),
			(3, '999999999999999@lid', 'LID Test', 0, 700000020),
			(4, 'status@broadcast', 'Status', 3, 700000030);

		INSERT INTO ZWAGROUPMEMBER VALUES
			(10, 2, '888888888888888@lid', 'Bob Test', 'Bob', 1);

		INSERT INTO ZWAMESSAGE VALUES
			(1, 1, NULL, 'direct-in', 0, 700000000.25, 'direct prototype text', 0, '15555550101@s.whatsapp.net'),
			(2, 1, NULL, 'direct-out', 1, 700000001, 'outbound prototype text', 0, ''),
			(3, 2, 10, 'group-in', 0, 700000002, 'group prototype text', 0, '120363000000000000@g.us'),
			(4, 2, 10, 'group-image', 0, 700000003, 'image caption', 1, '120363000000000000@g.us'),
			(5, 3, NULL, 'lid-in', 0, 700000004, 'lid prototype text', 0, '999999999999999@lid'),
			(6, 4, NULL, 'status-text', 0, 700000005, 'ignored status text', 0, 'status@broadcast'),
			(7, 1, NULL, 'duplicate-text', 0, 700000006, 'first duplicate', 0, '15555550101@s.whatsapp.net'),
			(8, 2, 10, 'duplicate-text', 0, 700000007, 'second duplicate', 0, '120363000000000000@g.us'),
			(9, 1, NULL, '   ', 0, 700000008, 'missing stanza', 0, '15555550101@s.whatsapp.net'),
			(10, 1, NULL, 'empty-text', 0, 700000009, '   ', 0, '15555550101@s.whatsapp.net');
	`)
	return path
}

// WriteWhatsAppAppleLID writes the matching LID.sqlite beside ChatStorage.sqlite.
func WriteWhatsAppAppleLID(t *testing.T, dir string) {
	t.Helper()
	ExecSQLite(t, filepath.Join(dir, "LID.sqlite"), `
		CREATE TABLE ZWAZACCOUNT (
			ZIDENTIFIER TEXT,
			ZPHONENUMBER TEXT
		);
		INSERT INTO ZWAZACCOUNT VALUES
			('999999999999999@lid', '15555550102'),
			('888888888888888@lid', '15555550103');
	`)
}

// ExecSQLite executes statements against a synthetic SQLite fixture and closes it.
func ExecSQLite(tb testing.TB, path, statements string) {
	tb.Helper()
	db, err := sql.Open("sqlite3", path)
	require.NoError(tb, err)
	defer func() { require.NoError(tb, db.Close()) }()
	_, err = db.ExecContext(tb.Context(), statements)
	require.NoError(tb, err)
}
