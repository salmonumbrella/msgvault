package store_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/identifiers"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestIdentifierHistory(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("vendor@example.test", "Vendor", "example.test")
	invoice := func(n int, account string) int64 {
		msg := f.NewMessage().WithSourceMessageID(strconv.Itoa(n)).WithSentAt(time.Unix(int64(n), 0)).Build()
		msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := f.Store.UpsertMessage(msg)
		require.NoError(t, err)
		require.NoError(t, f.Store.UpsertMessageBody(id, sql.NullString{String: "Account: " + account, Valid: true}, sql.NullString{}))
		return id
	}
	first := invoice(1, "001")
	for n := 2; n <= 4; n++ {
		invoice(n, "001")
	}
	fifth := invoice(5, "002")
	history, err := f.Store.IdentifierHistoryContext(ctx, fifth, 0, "account")
	require.NoError(t, err)
	require.Len(t, history.Pending, 1)
	c := history.Pending[0]
	require.Len(t, c.Previous, 4)
	assert.Equal(t, first, c.Previous[0].MessageID)
	assert.Equal(t, "002", c.Value)
	require.NoError(t, f.Store.ReviewIdentifierContext(ctx, fifth, c.Evidence, "dismiss"))
	require.ErrorIs(t, f.Store.ReviewIdentifierContext(ctx, fifth, c.Evidence, "acknowledge"), store.ErrStaleIdentifierChange)
	sixth := invoice(6, "002")
	history, err = f.Store.IdentifierHistoryContext(ctx, sixth, 0, "account")
	require.NoError(t, err)
	require.Len(t, history.Pending, 1)
	require.NoError(t, f.Store.ReviewIdentifierContext(ctx, sixth, history.Pending[0].Evidence, "acknowledge"))
	seventh := invoice(7, "002")
	history, err = f.Store.IdentifierHistoryContext(ctx, seventh, 0, "account")
	require.NoError(t, err)
	assert.Empty(t, history.Pending)
	require.Len(t, history.Values, 2)
	assert.True(t, history.Values[1].Known)
	invoice(8, "003\nYour verification code: 903761")
	history, err = f.Store.IdentifierHistoryContext(ctx, seventh, 0, "account")
	require.NoError(t, err)
	assert.Len(t, history.Values, 2)
	_, err = f.Store.DB().ExecContext(ctx, "DELETE FROM identifier_claims")
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, "UPDATE archive_metadata SET value='0' WHERE key='identifier_cursor'")
	require.NoError(t, err)
	for range 2 {
		more, err := f.Store.BackfillIdentifiersContext(ctx)
		require.NoError(t, err)
		assert.False(t, more)
	}
	after, err := f.Store.IdentifierHistoryContext(ctx, seventh, 0, "account")
	require.NoError(t, err)
	assert.Equal(t, history, after)
}

func TestIdentifierLinkedGuestsAndDraft(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	a := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
	b := f.EnsureParticipant("guest@exampel.test", "Guest", "exampel.test")
	var batch []*store.MessagePersistData
	for i, sender := range []int64{a, b} {
		msg := f.NewMessage().WithSourceMessageID(strconv.Itoa(i)).WithSentAt(time.Unix(int64(i+1), 0)).Build()
		msg.MessageType = []string{"slack", "teams"}[i]
		msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		batch = append(batch, &store.MessagePersistData{Message: msg, PreserveLabels: true, BodyText: sql.NullString{String: fmt.Sprintf("Account: 01234%d", i), Valid: true}})
	}
	if f.Store.IsPostgreSQL() {
		assert.True(t, f.Store.CanBatchPersistMessages(batch))
	}
	ids, err := f.Store.PersistMessagesContext(ctx, batch)
	require.NoError(t, err)
	require.Len(t, ids, 2)
	h, err := f.Store.IdentifierHistoryContext(ctx, ids[1], 0, "")
	require.NoError(t, err)
	assert.Empty(t, h.Pending)
	person, _, err := f.Store.CreatePersonFromParticipantContext(ctx, a)
	require.NoError(t, err)
	run := func(query string, args ...any) {
		_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind(query), args...)
		require.NoError(t, err)
	}
	run("INSERT INTO person_participants(person_id,participant_id) VALUES(?,?)", person.ID, b)
	h, err = f.Store.IdentifierHistoryContext(ctx, 0, person.ID, "")
	require.NoError(t, err)
	require.Len(t, h.Pending, 1)
	assert.Equal(t, "account", h.Pending[0].Kind)
	for _, d := range []identifiers.DraftProbe{{Parent: ids[1]}, {Subject: "Pay 012341"}, {Body: "012-341"}} {
		review, err := f.Store.DraftIdentifierReviewContext(ctx, d)
		require.NoError(t, err)
		assert.True(t, review.Pending)
	}
	for i, text := range []string{"Phone: +44 7700 900122", "I changed my number to +44 7700 900123"} {
		require.NoError(t, f.Store.UpsertMessageBody(ids[i], sql.NullString{String: text, Valid: true}, sql.NullString{}))
	}
	h, err = f.Store.IdentifierHistoryContext(ctx, 0, person.ID, "phone")
	require.NoError(t, err)
	require.Len(t, h.Pending, 1)
	assert.Equal(t, "+447700900123", h.Pending[0].Value)
	parent, err := f.Store.DraftIdentifierReviewContext(ctx, identifiers.DraftProbe{Parent: ids[1]})
	require.NoError(t, err)
	assert.True(t, parent.Pending)
	run("UPDATE messages SET message_type='email' WHERE id IN (?,?)", ids[0], ids[1])
	h, err = f.Store.IdentifierHistoryContext(ctx, 0, person.ID, "domain")
	require.NoError(t, err)
	require.Len(t, h.Pending, 1)
	assert.Equal(t, "example.test", h.Pending[0].NearDomain)
	run("INSERT INTO message_recipients(message_id,participant_id,recipient_type) VALUES(?,?,'from')", ids[1], b)
	run("UPDATE messages SET sender_id=NULL WHERE id=?", ids[1])
	for email, want := range map[string]bool{"guest@exampel.test": true, "unrelated@exampel.test": false} {
		review, err := f.Store.DraftIdentifierReviewContext(ctx, identifiers.DraftProbe{Recipients: []string{email}})
		require.NoError(t, err)
		assert.Equal(t, want, review.Pending, email)
	}
	require.NoError(t, f.Store.UpsertMessageRaw(ids[1], []byte("Reply-To: new@example.test\r\n\r\n")))
	review, err := f.Store.DraftIdentifierReviewContext(ctx, identifiers.DraftProbe{Recipients: []string{"new@example.test"}})
	require.NoError(t, err)
	assert.True(t, review.Pending)
	run("DELETE FROM person_participants WHERE participant_id=?", b)
	h, err = f.Store.IdentifierHistoryContext(ctx, ids[1], 0, "")
	require.NoError(t, err)
	assert.Empty(t, h.Pending)
}

func TestIdentifierLateImportAndMasking(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("payee@example.test", "Payee", "example.test")
	insert := func(n int, body string) int64 {
		msg := f.NewMessage().WithSentAt(time.Unix(int64(n), 0)).Build()
		msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := f.Store.PersistMessage(&store.MessagePersistData{Message: msg, BodyText: sql.NullString{String: body, Valid: true}})
		require.NoError(t, err)
		return id
	}
	current := insert(2, "Account: 001122")
	history := func() identifiers.History {
		h, err := f.Store.IdentifierHistoryContext(ctx, current, 0, "account")
		require.NoError(t, err)
		return h
	}
	assert.Empty(t, history().Pending)
	earlier := insert(1, "Account: 000111")
	h := history()
	require.Len(t, h.Pending, 1)
	evidence := h.Pending[0].Evidence
	run := func(q string, args ...any) {
		_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind(q), args...)
		require.NoError(t, err)
	}
	run("UPDATE messages SET subject='Your verification code' WHERE id=?", current)
	assert.Empty(t, history().Pending)
	run("UPDATE messages SET subject='' WHERE id=?", current)
	require.Len(t, history().Pending, 1)
	require.NoError(t, f.Store.UpsertMessageBody(current, sql.NullString{String: "Account: 003344", Valid: true}, sql.NullString{}))
	require.ErrorIs(t, f.Store.ReviewIdentifierContext(ctx, current, evidence, "dismiss"), store.ErrStaleIdentifierChange)
	run("DELETE FROM messages WHERE id=?", earlier)
	assert.Empty(t, history().Pending)
}

func TestIdentifierUpgradeRequiresExplicitBackfill(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("old@example.test", "Old", "example.test")
	msg := f.NewMessage().Build()
	msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
	id, err := f.Store.PersistMessage(&store.MessagePersistData{Message: msg, BodyText: sql.NullString{String: "Account: 002", Valid: true}})
	require.NoError(t, err)
	for _, statement := range []string{"DROP TABLE identifier_claims", "DROP TABLE identifier_decisions", "DELETE FROM archive_metadata WHERE key='identifier_cursor'", "UPDATE archive_metadata SET value='71' WHERE key='schema_version'"} {
		_, err = f.Store.DB().ExecContext(ctx, statement)
		require.NoError(t, err)
	}
	require.NoError(t, f.Store.InitSchemaUnlessCurrentContext(ctx))
	before, err := f.Store.IdentifierHistoryContext(ctx, id, 0, "account")
	require.NoError(t, err)
	assert.True(t, before.Incomplete)
	assert.Empty(t, before.Values)
	more, err := f.Store.BackfillIdentifiersContext(ctx)
	require.NoError(t, err)
	assert.False(t, more)
	after, err := f.Store.IdentifierHistoryContext(ctx, id, 0, "account")
	require.NoError(t, err)
	assert.False(t, after.Incomplete)
	require.Len(t, after.Values, 1)
	assert.Equal(t, "002", after.Values[0].Value)
}

func TestIdentifierReviewOrder(t *testing.T) {
	for _, decision := range []string{"acknowledge", "dismiss"} {
		t.Run(decision, func(t *testing.T) {
			f := storetest.New(t)
			sender := f.EnsureParticipant("payee@example.test", "Payee", "example.test")
			ctx := t.Context()
			var id int64
			for n := 1; n <= 3; n++ {
				msg := f.NewMessage().WithSentAt(time.Unix(int64(n), 0)).Build()
				msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
				var err error
				id, err = f.Store.PersistMessage(&store.MessagePersistData{Message: msg, BodyText: sql.NullString{String: fmt.Sprintf("Account: 00%d", n), Valid: true}})
				require.NoError(t, err)
			}
			h, err := f.Store.IdentifierHistoryContext(ctx, id, 0, "account")
			require.NoError(t, err)
			require.Len(t, h.Pending, 2)
			require.NoError(t, f.Store.ReviewIdentifierContext(ctx, id, h.Pending[1].Evidence, decision))
			require.NoError(t, f.Store.ReviewIdentifierContext(ctx, h.Pending[0].MessageID, h.Pending[0].Evidence, "acknowledge"))
			updated, err := f.Store.IdentifierHistoryContext(ctx, id, 0, "account")
			require.NoError(t, err)
			assert.Empty(t, updated.Pending)
			assert.Equal(t, decision == "acknowledge", updated.Values[2].Known)
		})
	}
}

func TestIdentifierDraftBareClaims(t *testing.T) {
	f := storetest.New(t)
	sender := f.EnsureParticipant("invoices@example.test", "Invoices", "example.test")
	for i, body := range []string{"Phone: +4420712344\nBIC: DEUTDEFF", "Phone: +4420712345\nBIC: DRESDEFF"} {
		m := f.NewMessage().WithSentAt(time.Unix(int64(i+1), 0)).Build()
		m.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		_, err := f.Store.PersistMessage(&store.MessagePersistData{Message: m, BodyText: sql.NullString{String: body, Valid: true}})
		require.NoError(t, err)
	}
	_, err := f.Store.DB().ExecContext(t.Context(), "UPDATE archive_metadata SET value='0' WHERE key='identifier_cursor'")
	require.NoError(t, err)
	for body, incomplete := range map[string]bool{"See you tomorrow": false, "BIC: DEUTDEFF": true, "Account: 000123": true} {
		review, err := f.Store.DraftIdentifierReviewContext(t.Context(), identifiers.DraftProbe{Body: body, Conversation: f.ConvID})
		require.NoError(t, err)
		assert.Equal(t, incomplete, review.Incomplete, body)
		assert.False(t, review.Pending, body)
	}
	for _, body := range []string{"Use +4420712345", "dresdeff"} {
		review, err := f.Store.DraftIdentifierReviewContext(t.Context(), identifiers.DraftProbe{Body: body})
		require.NoError(t, err)
		assert.True(t, review.Pending, body)
	}
}

func BenchmarkIdentifierCommonDomain(b *testing.B) {
	for _, n := range []int{1, 1000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			ctx := b.Context()
			st, err := store.OpenForTest(ctx, filepath.Join(b.TempDir(), "common.db"))
			require.NoError(b, err)
			b.Cleanup(func() { _ = st.Close() })
			require.NoError(b, st.InitSchema())
			src, err := st.GetOrCreateSource("gmail", "owner@example.test")
			require.NoError(b, err)
			conv, err := st.EnsureConversation(ctx, src.ID, "thread", "Invoices")
			require.NoError(b, err)
			db := st.DB()
			_, err = db.ExecContext(ctx, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO participants(id,email_address,domain) SELECT i,'vendor'||i||'@common.test','common.test' FROM seq`, n)
			require.NoError(b, err)
			for _, q := range []string{
				`INSERT INTO persons(id,vcard_uid) SELECT id,'contact'||id FROM participants`,
				`INSERT INTO person_participants(person_id,participant_id) SELECT id,id FROM participants`,
			} {
				_, err = db.ExecContext(ctx, q)
				require.NoError(b, err)
			}
			_, err = db.ExecContext(ctx, `INSERT INTO messages(id,source_id,conversation_id,sender_id,source_message_id,message_type) SELECT id,?,?,id,'invoice'||id,'email' FROM participants`, src.ID, conv)
			require.NoError(b, err)
			probe := identifiers.DraftProbe{Recipients: []string{"vendor1@common.test"}}
			b.ReportAllocs()
			for b.Loop() {
				_, err = st.DraftIdentifierReviewContext(ctx, probe)
				require.NoError(b, err)
			}
		})
	}
}

func TestIdentifierEnvelopeAfterMerge(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	const original, changed = "vendor@example.test", "vendor@exampel.test"
	f.PersistEmail(storetest.EmailSpec{From: original, SentAt: time.Unix(1, 0)})
	second := f.PersistEmail(storetest.EmailSpec{From: changed, SentAt: time.Unix(2, 0)})
	a := f.EnsureParticipant(original, "Vendor", "example.test")
	b := f.EnsureParticipant(changed, "Vendor", "exampel.test")
	person, _, err := f.Store.CreatePersonFromParticipantContext(ctx, a)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("INSERT INTO person_participants(person_id,participant_id) VALUES(?,?)"), person.ID, b)
	require.NoError(t, err)
	check := func() {
		t.Helper()
		for kind, want := range map[string]string{"domain": "exampel.test", "reply_address": changed} {
			h, err := f.Store.IdentifierHistoryContext(ctx, second, 0, kind)
			require.NoError(t, err)
			require.Len(t, h.Pending, 1, kind)
			assert.Equal(t, want, h.Pending[0].Value)
		}
		review, err := f.Store.DraftIdentifierReviewContext(ctx, identifiers.DraftProbe{Recipients: []string{changed}})
		require.NoError(t, err)
		assert.True(t, review.Pending)
	}
	check()
	require.NoError(t, f.Store.MergeParticipantsContext(ctx, b, a))
	check()
}

func TestIdentifierMultipartHistory(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("billing@example.test", "Billing", "example.test")
	var last int64
	for i, account := range []string{"001", "002"} {
		m := f.NewMessage().WithSentAt(time.Unix(int64(i+1), 0)).Build()
		m.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message:  m,
			BodyText: sql.NullString{String: "See invoice", Valid: true},
			BodyHTML: sql.NullString{String: "<p>Account: " + account + "</p>", Valid: true},
		})
		require.NoError(t, err)
		last = id
	}
	read := func() identifiers.History {
		h, err := f.Store.IdentifierHistoryContext(ctx, last, 0, "account")
		require.NoError(t, err)
		require.Len(t, h.Pending, 1)
		assert.Equal(t, "002", h.Pending[0].Value)
		return h
	}
	before := read()
	_, err := f.Store.DB().ExecContext(ctx, "DELETE FROM identifier_claims")
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, "UPDATE archive_metadata SET value='0' WHERE key='identifier_cursor'")
	require.NoError(t, err)
	more, err := f.Store.BackfillIdentifiersContext(ctx)
	require.NoError(t, err)
	assert.False(t, more)
	assert.Equal(t, before, read())
}

func TestIdentifierPreviewIgnoresExcludedCopies(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("vendor@example.test", "Vendor", "example.test")
	add := func(account string, sent bool) int64 {
		m := f.NewMessage().Build()
		m.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		m.IsFromMe = sent
		id, err := f.Store.PersistMessage(&store.MessagePersistData{Message: m, BodyText: sql.NullString{String: "Account: " + account, Valid: true}})
		require.NoError(t, err)
		return id
	}
	add("111", false)
	live := add("222", false)
	probe := identifiers.DraftProbe{Parent: live, Body: "Account: 222"}
	before, err := f.Store.DraftIdentifierReviewContext(ctx, probe)
	require.NoError(t, err)
	require.True(t, before.Pending)
	check := func() {
		start := time.Now()
		for range 10 {
			after, err := f.Store.DraftIdentifierReviewContext(ctx, probe)
			require.NoError(t, err)
			require.Equal(t, before, after)
		}
		t.Logf("10 previews took %v", time.Since(start))
	}
	check()
	deleted := add("222", false)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?"), deleted)
	require.NoError(t, err)
	for range 100 {
		add("222", true)
	}
	check()
}
