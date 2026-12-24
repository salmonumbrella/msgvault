package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/gmail"
	"go.kenn.io/msgvault/internal/store"
)

type incompleteIMAPBatch struct {
	diagnosticRawBatchClient

	checkedID string
}

func (*incompleteIMAPBatch) GetMessageLabelsBatch(_ context.Context, ids []string) ([]gmail.MessageLabelsBatchResult, error) {
	return []gmail.MessageLabelsBatchResult{{ID: ids[0], LabelIDs: []string{"INBOX"}}}, nil
}

func (c *incompleteIMAPBatch) FetchedSourceMessageMatches(id, _, _ string) (bool, bool, error) {
	c.checkedID = id
	return false, false, nil
}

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
	assert.Equal(t, key, client.checkedID)
	assert.Empty(t, result.acknowledged)
	assert.EqualValues(t, 1, cp.ErrorsCount)
	assert.Zero(t, sum.MessagesUndeliverable)
}
