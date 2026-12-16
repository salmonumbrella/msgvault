package store_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPriorContactChatPeerScope(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		otherSource, group, current, absentPeer bool
		want                                    string
	}{
		{name: "same source peer", want: "prior_contact"},
		{name: "other source peer", otherSource: true, want: "fail_open"},
		{name: "group peer", group: true, want: "fail_open"},
		{name: "current thread fallback", current: true, absentPeer: true, want: "prior_contact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			ctx := t.Context()
			source, err := f.Store.GetOrCreateSourceContext(ctx, "signal", "owner@example.test")
			require.NoError(t, err)
			f.Source = source
			owner := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
			peer, err := f.Store.EnsureParticipantByPhone(ctx, "+12025550123", "Peer", "signal")
			require.NoError(t, err)
			third := f.EnsureParticipant("third@example.test", "Third", "example.test")
			current, err := f.Store.EnsureConversationWithType(source.ID, "current", "direct_chat", "Current")
			require.NoError(t, err)
			member := peer
			if tc.absentPeer {
				member = third
			}
			for _, p := range []int64{owner, member} {
				require.NoError(t, f.Store.EnsureConversationParticipant(current, p, "member"))
			}
			prior := current
			if !tc.current {
				priorSource := source
				if tc.otherSource {
					priorSource, err = f.Store.GetOrCreateSourceContext(ctx, "signal", "other@example.test")
					require.NoError(t, err)
				}
				prior, err = f.Store.EnsureConversationWithType(priorSource.ID, "prior", "direct_chat", "Prior")
				require.NoError(t, err)
				for _, p := range []int64{owner, peer} {
					require.NoError(t, f.Store.EnsureConversationParticipant(prior, p, "member"))
				}
				if tc.group {
					require.NoError(t, f.Store.EnsureConversationParticipant(prior, third, "member"))
				}
			}
			message := func(conv, sender int64, owned bool) int64 {
				msg := f.NewMessage().WithSentAt(time.Now().UTC()).WithIsFromMe(owned).Build()
				msg.ConversationID, msg.MessageType = conv, "signal"
				msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
				if tc.otherSource && conv == prior {
					msg.SourceID = priorSourceID(t, f, prior)
				}
				id, err := f.Store.PersistMessage(&store.MessagePersistData{Message: msg})
				require.NoError(t, err)
				return id
			}
			id := message(current, peer, false)
			message(prior, owner, true)
			checkContact(t, f, id, false, tc.want)
		})
	}
}

func priorSourceID(t *testing.T, f *storetest.Fixture, conversation int64) int64 {
	t.Helper()
	var id int64
	require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), f.Store.Rebind("SELECT source_id FROM conversations WHERE id=?"), conversation).Scan(&id))
	return id
}

func TestTriageDomainBareHostError(t *testing.T) {
	f := storetest.New(t)
	for _, value := range []string{"https://example.test", "example.test/path", "owner@example.test", "example.test:80"} {
		_, err := f.Store.RecordTriageFeedbackContext(t.Context(), store.TriageFeedbackInput{Source: "human", Category: "unsolicited", IdentifierType: "domain", Identifier: value})
		require.ErrorIs(t, err, store.ErrInvalidTriageFeedback)
		require.ErrorContains(t, err, "bare domain")
	}
}
