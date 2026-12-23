package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/gmail"
	"go.kenn.io/msgvault/internal/store"
)

type incompleteIMAPBatch struct{ diagnosticRawBatchClient }

func (*incompleteIMAPBatch) LabelsSnapshotComplete() bool { return false }

func TestIMAPNoticePreservesArchivedMessage(t *testing.T) {
	ctx := t.Context()
	e := attachmentPersistenceEnv(t)
	src, err := e.Store.GetOrCreateSource(sourceTypeIMAP, testEmail)
	require.NoError(t, err)
	conv, err := e.Store.EnsureConversation(ctx, src.ID, "thread", "Thread")
	require.NoError(t, err)
	const key = "INBOX|1"
	id, err := e.Store.UpsertMessage(&store.Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: key, MessageType: "email"})
	require.NoError(t, err)
	raw := []byte("From: alice@example.com\r\nSubject: Original\r\n\r\nSaved mail")
	require.NoError(t, e.Store.UpsertMessageRaw(id, raw))
	run, err := e.Store.StartSync(src.ID, "full")
	require.NoError(t, err)
	client := &incompleteIMAPBatch{}
	client.results = []gmail.RawMessageBatchResult{{ID: key, Err: gmail.ErrMessageUndeliverable}}
	syncer := New(client, e.Store, &Options{SourceType: sourceTypeIMAP})
	cp := &store.Checkpoint{}
	sum := &gmail.SyncSummary{}
	result, err := syncer.processBatch(ctx, run, src.ID, &gmail.MessageListResponse{Messages: []gmail.MessageID{{ID: key}}}, nil, cp, sum)
	require.NoError(t, err)
	assert.Empty(t, result.acknowledged)
	assert.EqualValues(t, 1, cp.ErrorsCount)
	assert.Zero(t, sum.MessagesUndeliverable)
	saved, err := e.Store.GetMessageRawContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, raw, saved)
}
