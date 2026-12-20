package whatsapp

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

type androidBatchProgress struct {
	importProgressRecorder

	pages [][3]int64
}

func (p *androidBatchProgress) OnProgress(processed, added, skipped int64) {
	p.pages = append(p.pages, [3]int64{processed, added, skipped})
}

func androidBatchFixture(t *testing.T) string {
	t.Helper()
	return createGroupParticipantsImportFixture(t, func(db *sql.DB) {
		_, err := db.ExecContext(t.Context(), `
			DELETE FROM chat WHERE _id=20;
			DELETE FROM message WHERE chat_row_id=20;
			INSERT INTO message VALUES
			(101,10,0,'bad',4,1700000001000,0,'reject this body',0,0),
			(102,10,1,'reply',NULL,1700000002000,0,'same page',0,0),
			(103,10,1,'later',NULL,1700000003000,0,'next page',0,0),
			(104,10,1,'extra',NULL,1700000004000,0,'past limit',0,0);
			CREATE TABLE message_quoted(message_row_id INTEGER, key_id TEXT);
			INSERT INTO message_quoted VALUES (102,'message-incoming'),(103,'reply'),(104,'bad');
			CREATE TABLE message_add_on(_id INTEGER,parent_message_row_id INTEGER,sender_jid_row_id INTEGER);
			CREATE TABLE message_add_on_reaction(message_add_on_row_id INTEGER,reaction TEXT,sender_timestamp INTEGER);
			INSERT INTO message_add_on VALUES (1,101,4),(2,102,4);
			INSERT INTO message_add_on_reaction VALUES (1,'👍',1700000005000),(2,'👍',1700000006000);`)
		require.NoError(t, err)
	})
}

func assertAndroidMembers(t *testing.T, db *sql.DB, phones ...string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT p.phone_number FROM conversation_participants cp
		JOIN participants p ON p.id = cp.participant_id
		JOIN conversations c ON c.id = cp.conversation_id
		WHERE c.source_conversation_id = '120255501234567-987654321@g.us'`)
	require.NoError(t, err)
	defer func() { assert.NoError(t, rows.Close()) }()
	var got []string
	for rows.Next() {
		var phone string
		require.NoError(t, rows.Scan(&phone))
		got = append(got, phone)
	}
	require.NoError(t, rows.Err())
	assert.ElementsMatch(t, phones, got)
}

func TestAndroidBatchMembershipFailureRollsBackFirstPage(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER reject_member BEFORE INSERT ON conversation_participants
		BEGIN SELECT RAISE(ABORT,'reject member'); END`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	summary, err := NewImporter(st, nil).Import(ctx, androidBatchFixture(t), opts)
	require.ErrorContains(t, err, "reject member")
	require.NotNil(t, summary)
	assert.Zero(t, summary.MessagesAdded)
	var stored int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM messages").Scan(&stored))
	assert.Zero(t, stored)
}

func TestAndroidBatchAllRejectedEnsuresSelfOnce(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(ctx, `
		CREATE TABLE member_attempts (participant_id INTEGER);
		CREATE TRIGGER count_member BEFORE INSERT ON conversation_participants
		BEGIN INSERT INTO member_attempts VALUES (NEW.participant_id); END;
		CREATE TRIGGER reject_message BEFORE INSERT ON messages
		BEGIN SELECT RAISE(ABORT,'reject message'); END;`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	summary, err := NewImporter(st, nil).Import(ctx, androidBatchFixture(t), opts)
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesAdded)
	assert.EqualValues(t, 5, summary.Errors)
	assertAndroidMembers(t, st.DB(), opts.Phone)
	var attempts int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM member_attempts").Scan(&attempts))
	assert.Equal(t, 1, attempts)
}

func TestAndroidBatchIsolatesRejectedSender(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER reject_sender BEFORE INSERT ON conversation_participants
		WHEN (SELECT phone_number FROM participants WHERE id=NEW.participant_id)='+12025550125'
		BEGIN SELECT RAISE(ABORT,'reject sender'); END`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	progress := &androidBatchProgress{}
	summary, err := NewImporter(st, progress).Import(ctx, androidBatchFixture(t), opts)
	require.NoError(t, err)
	require.Len(t, progress.errors, 1)
	assert.Contains(t, progress.errors[0], "reject sender")
	assert.EqualValues(t, 1, summary.Errors)
	assert.EqualValues(t, 4, summary.MessagesAdded)
	assert.Equal(t, [][3]int64{{5, 4, 0}}, progress.pages)
	assertAndroidMembers(t, st.DB(), opts.Phone, "+12025550124")
	var stored, rejected int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*),
		COUNT(CASE WHEN source_message_id='bad' THEN 1 END) FROM messages`).Scan(&stored, &rejected))
	assert.Equal(t, 4, stored)
	assert.Zero(t, rejected)
}

func TestAndroidBatchIsolatesFailedMessage(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	st.DB().SetMaxOpenConns(1)
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER reject_body BEFORE INSERT ON message_bodies
			WHEN NEW.body_text='reject this body' BEGIN SELECT RAISE(ABORT,'bad body'); END`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	opts.BatchSize = 3
	opts.Limit = 3
	progress := &androidBatchProgress{}
	summary, err := NewImporter(st, progress).Import(ctx, androidBatchFixture(t), opts)
	require.NoError(t, err)
	require.Len(t, progress.errors, 1)
	assert.Contains(t, progress.errors[0], "bad body")
	assert.EqualValues(t, 1, summary.Errors)
	assert.EqualValues(t, 1, summary.ReactionsAdded)
	assert.EqualValues(t, 3, summary.MessagesAdded)
	assert.Equal(t, [][3]int64{{3, 2, 0}, {4, 3, 0}}, progress.pages)
	var messages, replies, reactions int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*),
			COUNT(CASE WHEN (m.source_message_id='reply' AND p.source_message_id='message-incoming')
			OR (m.source_message_id='later' AND p.source_message_id='reply') THEN 1 END),
			(SELECT COUNT(*) FROM reactions)
			FROM messages m LEFT JOIN messages p ON p.id=m.reply_to_message_id`).Scan(&messages, &replies, &reactions))
	assert.Equal(t, 3, messages)
	assert.Equal(t, 2, replies)
	assert.Equal(t, 1, reactions)
	assertAndroidMembers(t, st.DB(), opts.Phone, "+12025550124")
}

func TestAndroidBatchRollbackKeepsLastCheckpoint(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER abort_page BEFORE INSERT ON message_bodies
			WHEN NEW.body_text='next page' BEGIN SELECT RAISE(ROLLBACK,'abort page'); END`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	opts.BatchSize = 2
	progress := &androidBatchProgress{}
	summary, err := NewImporter(st, progress).Import(ctx, androidBatchFixture(t), opts)
	require.ErrorContains(t, err, "abort page")
	require.NotNil(t, summary)
	assert.EqualValues(t, 2, summary.MessagesAdded)
	assertAndroidMembers(t, st.DB(), opts.Phone, "+12025550124", "+12025550125")
	assert.Equal(t, [][3]int64{{2, 2, 0}}, progress.pages)
	var processed, added, stored, counted int
	var status string
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT status,messages_processed,messages_added,
			(SELECT COUNT(*) FROM messages),(SELECT SUM(message_count) FROM conversations)
			FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status, &processed, &added, &stored, &counted))
	assert.Equal(t, "failed", status)
	assert.Equal(t, 2, processed)
	assert.Equal(t, 2, added)
	assert.Equal(t, 2, stored)
	assert.Equal(t, 2, counted)
}

func TestAndroidBatchReplyErrorFailsSyncAfterSiblingCommits(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER reject_reply BEFORE UPDATE OF reply_to_message_id ON messages
		WHEN NEW.source_message_id='reply' AND NEW.reply_to_message_id IS NOT NULL
		BEGIN SELECT RAISE(ABORT,'reject reply'); END`)
	require.NoError(t, err)
	opts := DefaultOptions()
	opts.Phone = "+12025550123"
	progress := &androidBatchProgress{}
	summary, err := NewImporter(st, progress).Import(ctx, androidBatchFixture(t), opts)
	require.ErrorContains(t, err, "link reply")
	require.NotNil(t, summary)
	assert.EqualValues(t, 4, summary.MessagesAdded)
	assertAndroidMembers(t, st.DB(), opts.Phone, "+12025550124", "+12025550125")
	assert.Equal(t, [][3]int64{{5, 4, 0}}, progress.pages)
	var status string
	var stored, failed, linked int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT status,
		(SELECT COUNT(*) FROM messages),
		(SELECT COUNT(*) FROM messages WHERE source_message_id='reply'),
		(SELECT COUNT(*) FROM messages WHERE source_message_id='later' AND reply_to_message_id IS NOT NULL)
		FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status, &stored, &failed, &linked))
	assert.Equal(t, "failed", status)
	assert.Equal(t, 4, stored)
	assert.Zero(t, failed)
	assert.Zero(t, linked)
}
