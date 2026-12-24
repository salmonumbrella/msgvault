package imessage

import (
	"fmt"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func legacyTapback(t *testing.T) *evidenceFixture {
	t.Helper()
	f := newTapbackFixture(t)
	_, err := f.chat.ExecContext(t.Context(), `INSERT INTO message(guid,date,text) VALUES('heart',700000001,'Loved photo');
 UPDATE message SET service='iMessage';
 INSERT INTO chat VALUES('chat','','chat');
 INSERT INTO chat_message_join VALUES(1,1),(1,2);`)
	require.NoError(t, err)
	f.importChat(t, f.client(t))
	_, err = f.chat.ExecContext(t.Context(), `UPDATE message SET associated_message_guid='p:0/target',associated_message_type=2000 WHERE ROWID=2`)
	require.NoError(t, err)
	return f
}

func legacyTapbackWithOtherChat(t *testing.T) (*evidenceFixture, *ImportSummary) {
	t.Helper()
	ctx := t.Context()
	f := legacyTapback(t)
	_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,service) VALUES('other',700000002,'Other','iMessage');
 INSERT INTO chat VALUES('other','','other');
 INSERT INTO chat_message_join VALUES(2,3)`)
	require.NoError(t, err)
	c := f.client(t)
	c.ResumeAfter(ctx, 2, "heart")
	summary := f.importChat(t, c)
	require.Equal(t, 1, summary.MessagesAdded)
	return f, summary
}

func TestTapbackCleanupArchiveReads(t *testing.T) {
	testutil.SkipIfPostgres(t, "counts SQLite raw payload reads with a temporary view")
	ctx := t.Context()
	f, _ := legacyTapbackWithOtherChat(t)
	stored, err := f.st.StoredMessagesContext(ctx, f.srcID, rawFormatIMessage, []string{"1", "2", "3"})
	require.NoError(t, err)
	require.Len(t, stored, 3)
	require.NotEqual(t, stored["1"].ConversationID, stored["3"].ConversationID)

	// Without a cursor, only a matching candidate can establish overlap.
	require.NoError(t, f.st.UpdateSourceSyncState(ctx, f.srcID, ""))

	// Count projected payloads, including repeated reads within one cleanup.
	db := f.st.DB()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	var reads []int64
	err = conn.Raw(func(raw any) error {
		sqliteConn, ok := raw.(*sqlite3.SQLiteConn)
		if !ok {
			return fmt.Errorf("expected SQLite connection, got %T", raw)
		}
		return sqliteConn.RegisterFunc("record_raw", func(id int64, data []byte) []byte {
			reads = append(reads, id)
			return data
		}, false)
	})
	require.NoError(t, conn.Close())
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TEMP VIEW message_raw AS
 SELECT message_id, record_raw(message_id, raw_data) AS raw_data, raw_format, compression, encryption_version
 FROM main.message_raw`)
	require.NoError(t, err)
	for _, candidates := range []int{1, 0} {
		var want []int64
		if candidates == 1 {
			want = []int64{stored["1"].ID, stored["2"].ID}
		} else {
			_, err = f.chat.ExecContext(ctx, "UPDATE message SET associated_message_type=NULL WHERE ROWID=2")
			require.NoError(t, err)
		}
		for _, preview := range []bool{true, false} {
			reads = nil
			plan, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, preview)
			require.NoError(t, err)
			assert.Equal(t, candidates == 0, plan.Unverified)
			assert.Len(t, plan.MessageIDs, candidates)
			assert.ElementsMatch(t, want, reads, "candidates=%d preview=%t", candidates, preview)
		}
	}

	_, err = f.chat.ExecContext(ctx, "ALTER TABLE message DROP COLUMN associated_message_guid")
	require.NoError(t, err)
	reads = nil
	_, err = f.client(t).CleanTapbacks(ctx, f.st, f.srcID, true)
	require.ErrorContains(t, err, "column")
	assert.Empty(t, reads)
}

func TestTapbackCleanupVerifiedZeroVsDisjoint(t *testing.T) {
	ctx := t.Context()
	f := newEvidenceFixture(t)
	testutil.AddIMessageTapbackColumns(t, f.chat)
	for _, disjoint := range []bool{false, true} {
		if disjoint {
			_, err := f.chat.ExecContext(ctx, `UPDATE message SET ROWID=ROWID+100, guid='other-' || guid`)
			require.NoError(t, err)
		}
		for _, preview := range []bool{true, false} {
			plan, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, preview)
			require.NoError(t, err)
			assert.Equal(t, disjoint, plan.Unverified, "preview=%t", preview)
			assert.Empty(t, plan.MessageIDs)
		}
	}
}

func TestTapbackCleanupRejectsConflictingCursorAnchor(t *testing.T) {
	ctx := t.Context()
	f, summary := legacyTapbackWithOtherChat(t)
	f.saveCursor(t, summary, false)
	_, err := f.chat.ExecContext(ctx, "UPDATE message SET guid='wrong-source' WHERE ROWID=3")
	require.NoError(t, err)
	for _, preview := range []bool{true, false} {
		plan, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, preview)
		require.ErrorAs(t, err, new(*MessageIdentityMismatchError))
		assert.Empty(t, plan.MessageIDs)
		f.assertTapbacks(t)
	}
}

func TestTapbackCleanupChecksAllTargetsBeforeWriting(t *testing.T) {
	ctx := t.Context()
	f, _ := legacyTapbackWithOtherChat(t)
	_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,service) VALUES('like',700000003,'Liked other','iMessage');
 INSERT INTO chat_message_join VALUES(2,4)`)
	require.NoError(t, err)
	c := f.client(t)
	c.ResumeAfter(ctx, 3, "other")
	require.Equal(t, 1, f.importChat(t, c).MessagesAdded)
	_, err = f.chat.ExecContext(ctx, `UPDATE message SET guid='wrong' WHERE ROWID=3;
 UPDATE message SET associated_message_guid='wrong',associated_message_type=2001 WHERE ROWID=4`)
	require.NoError(t, err)
	for _, preview := range []bool{true, false} {
		plan, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, preview)
		var mismatch *MessageIdentityMismatchError
		require.ErrorAs(t, err, &mismatch)
		assert.Equal(t, int64(3), mismatch.ROWID)
		assert.Empty(t, plan.MessageIDs)
		assert.Zero(t, plan.UpdatedTargets)
		f.assertTapbacks(t)
	}
}

func TestTapbackCleanupScansOnlyEventColumns(t *testing.T) {
	f := legacyTapback(t)
	// An ordinary row with an unscannable date must never reach the event scanner.
	_, err := f.chat.ExecContext(t.Context(), `
 ALTER TABLE message DROP COLUMN text;
 ALTER TABLE message DROP COLUMN attributedBody;
 ALTER TABLE message DROP COLUMN associated_message_emoji;
 ALTER TABLE chat_message_join DROP COLUMN message_id;
 UPDATE message SET date='invalid' WHERE guid='target'`)
	require.NoError(t, err)
	c := f.client(t)
	for _, preview := range []bool{true, false} {
		plan, err := c.CleanTapbacks(t.Context(), f.st, f.srcID, preview)
		require.NoError(t, err)
		require.Len(t, plan.MessageIDs, 1)
	}
}

func TestTapbackCleanup(t *testing.T) {
	f := legacyTapback(t)
	ctx := t.Context()
	c := f.client(t)
	f.importChat(t, c)
	f.assertTapbacks(t, tapbackResult{"peer@example.test", "love"})
	_, err := f.st.BackfillFTS(nil)
	require.NoError(t, err)
	current := f.srcID
	check := func(n int, preview string) {
		t.Helper()
		q := search.ParseOR("Loved")
		q.DeletionScope = search.DeletionScopeActive
		ids, _, err := f.st.SearchMessageIDsQueryContext(ctx, q, 10)
		require.NoError(t, err)
		assert.Len(t, ids, n-1)
		var count int
		var got string
		var latest bool
		require.NoError(t, f.st.DB().QueryRowContext(ctx, f.st.Rebind(`SELECT message_count,last_message_preview,
 last_message_at=(SELECT MAX(sent_at) FROM messages WHERE deleted_at IS NULL) FROM conversations WHERE source_id=?`), current).Scan(&count, &got, &latest))
		counts, err := f.st.SourceMessageCountsContext(ctx)
		require.NoError(t, err)
		assert.Equal(t, n, count)
		assert.Equal(t, int64(n), counts[current].Live)
		assert.Equal(t, preview, got)
		assert.True(t, latest)
	}
	check(2, "Loved photo")
	plan, err := c.CleanTapbacks(ctx, f.st, f.srcID, true)
	require.NoError(t, err)
	require.Len(t, plan.MessageIDs, 1)
	assert.Zero(t, plan.UpdatedTargets)
	check(2, "Loved photo")
	id := plan.MessageIDs[0]
	body, raw, err := f.st.GetMessageBodyAndRawContext(ctx, id)
	require.NoError(t, err)
	require.NotEmpty(t, raw)
	require.NotEmpty(t, body)
	result, err := c.CleanTapbacks(ctx, f.st, f.srcID, false)
	require.NoError(t, err)
	assert.Equal(t, plan, result)
	const batch = "tapbacks-20261219-123456-deadbeef"
	cacheCheckpoint := func() func(bool) {
		t.Helper()
		if f.st.IsPostgreSQL() {
			return func(bool) {}
		}
		var seq int64
		require.NoError(t, f.st.DB().QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM cache_related_change_journal`).Scan(&seq))
		return func(want bool) {
			t.Helper()
			invalid, err := f.st.CachedMessageFactsInvalidated(ctx, seq)
			require.NoError(t, err)
			assert.Equal(t, want, invalid)
		}
	}
	if !f.st.IsPostgreSQL() {
		_, err = f.st.DB().ExecContext(ctx, `CREATE TRIGGER fail_stats BEFORE UPDATE ON conversations BEGIN SELECT RAISE(ABORT,'stats failed'); END`)
		require.NoError(t, err)
		n, err := f.st.HideTapbacks(ctx, f.srcID, result.MessageIDs, batch)
		require.ErrorContains(t, err, "stats failed")
		assert.Zero(t, n)
		check(2, "Loved photo")
		_, err = f.st.DB().ExecContext(ctx, "DROP TRIGGER fail_stats")
		require.NoError(t, err)
	}
	assertInvalidated := cacheCheckpoint()
	n, err := f.st.HideTapbacks(ctx, f.srcID, result.MessageIDs, batch)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	assertInvalidated(true)
	check(1, "hello")
	gotBody, gotRaw, err := f.st.GetMessageBodyAndRawContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, body, gotBody)
	assert.Equal(t, raw, gotRaw)
	again, err := c.CleanTapbacks(ctx, f.st, f.srcID, false)
	require.NoError(t, err)
	assert.Empty(t, again.MessageIDs)
	check(1, "hello")
	dest, err := f.st.GetOrCreateSource("apple_messages", "destination")
	require.NoError(t, err)
	_, err = f.st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: f.srcID, IntoSourceID: dest.ID})
	require.NoError(t, err)
	current = dest.ID
	for _, want := range []int64{1, 0} {
		assertInvalidated := cacheCheckpoint()
		n, err = f.st.UndoTapbacks(ctx, batch)
		require.NoError(t, err)
		assertInvalidated(want > 0)
		assert.Equal(t, want, n)
		check(2, "Loved photo")
	}
	f.assertTapbacks(t, tapbackResult{"peer@example.test", "love"})
}

func TestTapbackCleanupPreservesConfiguredOwner(t *testing.T) {
	ctx := t.Context()
	f := newTapbackFixture(t)
	_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,is_from_me) VALUES('heart',700000001,'Loved photo',1)`)
	require.NoError(t, err)
	f.importChat(t, f.client(t))
	_, err = f.chat.ExecContext(ctx, `UPDATE message SET associated_message_guid='target',associated_message_type=2000 WHERE ROWID=2`)
	require.NoError(t, err)
	const owner = "owner@example.test"
	f.importChat(t, f.client(t, WithOwnerHandle(owner)))
	f.assertTapbacks(t, tapbackResult{owner, "love"})

	for _, preview := range []bool{true, false} {
		result, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, preview)
		require.NoError(t, err)
		assert.Empty(t, result.MessageIDs, "preview=%t", preview)
		assert.Zero(t, result.UpdatedTargets, "preview=%t", preview)
		assert.Equal(t, "sender mismatch", result.Outcomes[2], "preview=%t", preview)
		f.assertTapbacks(t, tapbackResult{owner, "love"})
	}
}

func TestTapbackCleanupWithoutOriginalOwner(t *testing.T) {
	ctx := t.Context()
	f := newTapbackFixture(t)
	_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,is_from_me) VALUES('heart',700000001,'Loved photo',1)`)
	require.NoError(t, err)
	const owner = "owner@example.test"
	c := f.client(t, WithOwnerHandle(owner))
	f.importChat(t, c)
	_, err = f.st.EnsureParticipantContext(ctx, defaultOwnerEmail, "Me", "")
	require.NoError(t, err)
	_, err = f.chat.ExecContext(ctx, `UPDATE message SET associated_message_guid='target',associated_message_type=2000 WHERE ROWID=2`)
	require.NoError(t, err)
	f.importChat(t, c)
	f.assertTapbacks(t, tapbackResult{owner, "love"})

	result, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, false)
	require.NoError(t, err)
	assert.Empty(t, result.MessageIDs)
	assert.Zero(t, result.UpdatedTargets)
	assert.Equal(t, "sender mismatch", result.Outcomes[2])
	f.assertTapbacks(t, tapbackResult{owner, "love"})
}

func TestTapbackCleanupHistory(t *testing.T) {
	for _, tc := range []struct {
		name, change   string
		eligible, fail bool
	}{
		{"fresh reaction", "", true, false},
		{"missing event", "DELETE FROM message WHERE ROWID=2", false, false},
		{"missing target", "DELETE FROM message WHERE ROWID=1", false, false},
		{"ambiguous", "INSERT INTO message(guid,date) VALUES('target',700000002)", false, false},
		{"missing sender", "UPDATE message SET handle_id=10 WHERE ROWID=2", false, false},
		{"mismatch", "UPDATE message SET guid='wrong' WHERE ROWID=2", false, true},
		{"unmatched", "UPDATE message SET associated_message_type=3000 WHERE ROWID=2", false, false},
		{"later removal", `INSERT INTO chat VALUES('other','','other'); INSERT INTO chat_message_join VALUES(2,2);
 INSERT INTO handle(id) VALUES('Peer@example.test');
 INSERT INTO message(guid,date,handle_id,associated_message_guid,associated_message_type) VALUES('remove',700000002,2,'target',3000)`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := legacyTapback(t)
			if tc.change != "" {
				_, err := f.chat.ExecContext(t.Context(), tc.change)
				require.NoError(t, err)
			}
			stored, err := f.st.StoredMessagesContext(t.Context(), f.srcID, rawFormatIMessage, []string{"2"})
			require.NoError(t, err)
			var want []int64
			if tc.eligible {
				require.Contains(t, stored, "2")
				want = []int64{stored["2"].ID}
			}
			c := f.client(t)
			c.pageSize = 2
			for _, preview := range []bool{true, false} {
				result, err := c.CleanTapbacks(t.Context(), f.st, f.srcID, preview)
				if tc.fail {
					require.Error(t, err)
					continue
				}
				require.NoError(t, err)
				assert.ElementsMatch(t, want, result.MessageIDs)
				if tc.change == "" && !preview {
					f.assertTapbacks(t, tapbackResult{"peer@example.test", "love"})
				} else {
					f.assertTapbacks(t)
				}
			}
		})
	}
	t.Run("owner configured after import", func(t *testing.T) {
		ctx := t.Context()
		f := newTapbackFixture(t)
		_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,is_from_me) VALUES('heart',700000001,'Loved photo',1)`)
		require.NoError(t, err)
		f.importChat(t, f.client(t))
		_, err = f.chat.ExecContext(ctx, `UPDATE message SET associated_message_guid='target',associated_message_type=2000 WHERE ROWID=2`)
		require.NoError(t, err)
		c := f.client(t, WithOwnerHandle("owner@example.test"))
		f.importChat(t, c)
		result, err := c.CleanTapbacks(ctx, f.st, f.srcID, false)
		require.NoError(t, err)
		assert.Len(t, result.MessageIDs, 1)
		f.assertTapbacks(t, tapbackResult{"owner@example.test", "love"})
	})
	t.Run("missing event GUID without cursor", func(t *testing.T) {
		ctx := t.Context()
		f := legacyTapback(t)
		require.NoError(t, f.st.UpdateSourceSyncState(ctx, f.srcID, ""))
		f.setRaw(t, `{}`)
		result, err := f.client(t).CleanTapbacks(ctx, f.st, f.srcID, false)
		require.NoError(t, err)
		assert.Equal(t, "missing event GUID", result.Outcomes[2])
		assert.Empty(t, result.MessageIDs)
		f.assertTapbacks(t)
	})
	t.Run("legacy sticker", func(t *testing.T) {
		ctx := t.Context()
		f := newImportFixture(t, attachmentpolicy.Policy{})
		_, err := f.db.ExecContext(ctx, `UPDATE message SET guid='target' WHERE ROWID=1;
 UPDATE message SET guid='sticker' WHERE ROWID=2;
 DELETE FROM message_attachment_join WHERE message_id=1;
 UPDATE attachment SET is_sticker=1`)
		require.NoError(t, err)
		_, err = f.c.Import(ctx, f.st, f.source)
		require.NoError(t, err)
		importedAttachment(t, f.st, f.source, "2")
		testutil.AddIMessageTapbackColumns(t, f.db)
		_, err = f.db.ExecContext(ctx, `UPDATE message SET associated_message_guid='target',associated_message_type=2007 WHERE ROWID=2`)
		require.NoError(t, err)
		c, err := NewClient(ctx, f.path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		for _, preview := range []bool{true, false} {
			result, err := c.CleanTapbacks(ctx, f.st, f.source, preview)
			require.NoError(t, err)
			assert.Empty(t, result.MessageIDs)
			assert.Equal(t, "has attachment", result.Outcomes[2])
			assert.Zero(t, result.UpdatedTargets)
		}
	})
	t.Run("retained alias", func(t *testing.T) {
		f := legacyTapback(t)
		ctx := t.Context()
		_, err := f.chat.ExecContext(ctx, `INSERT INTO handle(id) VALUES('alias@example.test');
 INSERT INTO message(guid,date,handle_id,associated_message_guid,associated_message_type) VALUES('like',700000002,2,'target',2001)`)
		require.NoError(t, err)
		c := f.client(t)
		c.ResumeAfter(ctx, 2, "heart")
		f.importChat(t, c)
		peer, err := f.st.EmailParticipantContext(ctx, "peer@example.test")
		require.NoError(t, err)
		alias, err := f.st.EmailParticipantContext(ctx, "alias@example.test")
		require.NoError(t, err)
		require.NoError(t, f.st.MergeParticipants(alias, peer))
		_, err = f.chat.ExecContext(ctx, "DELETE FROM message WHERE ROWID=3")
		require.NoError(t, err)
		result, err := c.CleanTapbacks(ctx, f.st, f.srcID, false)
		require.NoError(t, err)
		assert.Equal(t, "superseded", result.Outcomes[2])
		f.assertTapbacks(t, tapbackResult{"peer@example.test", "like"})
	})
	t.Run("hidden target", func(t *testing.T) {
		f := legacyTapback(t)
		_, err := f.st.DB().ExecContext(t.Context(), "UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE source_message_id='1'")
		require.NoError(t, err)
		result, err := f.client(t).CleanTapbacks(t.Context(), f.st, f.srcID, false)
		require.NoError(t, err)
		assert.Empty(t, result.MessageIDs)
		f.assertTapbacks(t)
	})
	for _, tc := range []struct{ reason, history string }{
		{"incomplete event", `INSERT INTO message(guid,date,associated_message_guid,associated_message_type) VALUES('emoji',700000003,'target',2006)`},
		{"unmatched removal", `INSERT INTO message(guid,date,associated_message_guid,associated_message_type) VALUES('remove',699999999,'target',3000)`},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f := legacyTapback(t)
			ctx := t.Context()
			_, err := f.chat.ExecContext(ctx, `INSERT INTO message(guid,date,text,is_from_me) VALUES('owner',700000002,'Liked photo',1)`)
			require.NoError(t, err)
			c := f.client(t)
			c.ResumeAfter(ctx, 2, "heart")
			f.importChat(t, c)
			_, err = f.chat.ExecContext(ctx, `UPDATE message SET associated_message_guid='target',associated_message_type=2001 WHERE ROWID=3;`+tc.history)
			require.NoError(t, err)
			stored, err := f.st.StoredMessagesContext(ctx, f.srcID, rawFormatIMessage, []string{"3"})
			require.NoError(t, err)
			require.Contains(t, stored, "3")
			for _, preview := range []bool{true, false, false} {
				result, err := c.CleanTapbacks(ctx, f.st, f.srcID, preview)
				require.NoError(t, err)
				assert.Equal(t, []int64{stored["3"].ID}, result.MessageIDs)
				assert.Equal(t, tc.reason, result.Outcomes[2])
				assert.Equal(t, "final reaction", result.Outcomes[3])
				if preview {
					f.assertTapbacks(t)
				} else {
					f.assertTapbacks(t, tapbackResult{defaultOwnerEmail, "like"})
				}
			}
		})
	}
}

func TestTapbackCleanupRollback(t *testing.T) {
	testutil.SkipIfPostgres(t, "injects SQLite trigger failures")
	f := legacyTapback(t)
	ctx := t.Context()
	c := f.client(t)
	_, err := f.st.DB().ExecContext(ctx, `CREATE TRIGGER fail_flush BEFORE INSERT ON reactions BEGIN SELECT RAISE(ABORT,'flush failed'); END`)
	require.NoError(t, err)
	result, err := c.CleanTapbacks(ctx, f.st, f.srcID, false)
	require.ErrorContains(t, err, "flush failed")
	assert.Empty(t, result.MessageIDs)
	f.assertTapbacks(t)
	var visible, count int
	require.NoError(t, f.st.DB().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM messages WHERE deleted_at IS NULL), message_count FROM conversations`).Scan(&visible, &count))
	assert.Equal(t, 2, visible)
	assert.Equal(t, 2, count)
	_, err = f.st.DB().ExecContext(ctx, "DROP TRIGGER fail_flush")
	require.NoError(t, err)
	result, err = c.CleanTapbacks(ctx, f.st, f.srcID, false)
	require.NoError(t, err)
	require.Len(t, result.MessageIDs, 1)
	retry, err := c.CleanTapbacks(ctx, f.st, f.srcID, true)
	require.NoError(t, err)
	assert.Equal(t, 1, result.UpdatedTargets)
	assert.Zero(t, retry.UpdatedTargets)
	assert.Equal(t, result.MessageIDs, retry.MessageIDs)
	assert.Equal(t, result.Outcomes, retry.Outcomes)
}

func TestReconcileTapbacksKeepsOnlyNewerReaction(t *testing.T) {
	s := testutil.NewTestStore(t)
	reaction := func(value string, date int64) store.ReactionRef {
		return store.ReactionRef{ParticipantID: 1, Type: "tapback", Value: value, CreatedAt: appleTimestampToTime(date)}
	}
	newer, older := reaction("like", 30), reaction("love", 10)
	for _, existing := range [][]store.ReactionRef{{newer, older}, {older, newer}} {
		replayed := reaction("laugh", 20)
		states := map[int64]*store.ReactionRef{1: &replayed}
		latest := map[int64]appliedTapback{1: {Date: 20}}
		got, changed := reconcileTapbacks(s, states, latest, existing, nil)
		assert.True(t, changed)
		assert.Equal(t, []store.ReactionRef{newer}, got)
	}
}
