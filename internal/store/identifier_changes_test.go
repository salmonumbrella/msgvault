package store_test

import (
	"database/sql"
	"fmt"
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
		msg := f.NewMessage().WithSourceMessageID(fmt.Sprint(n)).WithSentAt(time.Unix(int64(n), 0)).Build()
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
		msg := f.NewMessage().WithSourceMessageID(fmt.Sprint(i)).WithSentAt(time.Unix(int64(i+1), 0)).Build()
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
	run("UPDATE messages SET message_type='email' WHERE id IN (?,?)", ids[0], ids[1])
	h, err = f.Store.IdentifierHistoryContext(ctx, 0, person.ID, "domain")
	require.NoError(t, err)
	require.Len(t, h.Pending, 1)
	assert.Equal(t, "example.test", h.Pending[0].NearDomain)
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
