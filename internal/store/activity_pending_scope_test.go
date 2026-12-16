package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/sourcescope"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestActivityPendingRespectsSourceAndSenderScope(t *testing.T) {
	f := storetest.New(t)
	st, source := f.Store, f.Source
	otherSource, err := st.GetOrCreateSource("gmail", "other@example.test")
	require.NoError(t, err)
	id := f.PersistEmail(storetest.EmailSpec{From: "allowed@example.test", Subject: "pending", SentAt: time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)})
	msg, err := st.GetMessage(id)
	require.NoError(t, err)
	for _, kind := range []string{"unscanned", "message", "conversation", "participant sender", "participant recipient"} {
		t.Run(kind, func(t *testing.T) {
			_, err := st.DB().ExecContext(t.Context(), `DELETE FROM activity_projection_queue`)
			require.NoError(t, err)
			if kind != "unscanned" {
				require.NoError(t, st.SetActivityWatermarkContext(t.Context(), id))
			}
			_, err = st.DB().ExecContext(t.Context(), `DELETE FROM activity_projection_participant_queue`)
			require.NoError(t, err)
			_, err = st.DB().ExecContext(t.Context(), `DELETE FROM activity_projection_conversation_queue`)
			require.NoError(t, err)
			switch kind {
			case "message":
				_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO activity_projection_queue (message_id, revision, processed_revision, queued_at) VALUES (?, 1, 0, CURRENT_TIMESTAMP)`), id)
			case "conversation":
				_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO activity_projection_conversation_queue (conversation_id) VALUES (?)`), msg.ConversationID)
			case "participant sender", "participant recipient":
				var participant int64
				require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind(`SELECT sender_id FROM messages WHERE id = ?`), id).Scan(&participant))
				if kind == "participant recipient" {
					participant, err = st.EnsureParticipantByIdentifierContext(t.Context(), "email", "recipient@example.test", "Recipient")
					require.NoError(t, err)
					_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO message_recipients (message_id, participant_id, recipient_type) VALUES (?, ?, 'to')`), id, participant)
					require.NoError(t, err)
					_, err = st.DB().ExecContext(t.Context(), `DELETE FROM activity_projection_queue`)
					require.NoError(t, err)
				}
				_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO activity_projection_participant_queue (participant_id, after_message_id, through_message_id) VALUES (?, 0, ?)`), participant, id)
			case "unscanned":
				err = st.SetActivityWatermarkContext(t.Context(), 0)
			}
			require.NoError(t, err)
			pending, err := st.ActivityProjectionPendingContext(t.Context())
			require.NoError(t, err)
			assert.True(t, pending)
			for _, tc := range []struct {
				name      string
				sourceIDs []int64
				sender    string
				want      bool
			}{
				{"allowed", []int64{source.ID}, "allowed@example.test", true},
				{"other source", []int64{otherSource.ID}, "allowed@example.test", false},
				{"other sender", []int64{source.ID}, "denied@example.test", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx := sourcescope.WithSourceIDs(t.Context(), tc.sourceIDs)
					ctx = sourcescope.WithIncomingSenders(ctx, map[int64][]string{source.ID: {tc.sender}})
					pending, err := st.ActivityProjectionPendingContext(ctx)
					require.NoError(t, err)
					assert.Equal(t, tc.want, pending)
				})
			}
		})
	}
}
