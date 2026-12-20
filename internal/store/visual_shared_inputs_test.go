package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func sharedVisualRequest(claim store.VisualWorkClaim) store.SharedVisualInputRequest {
	return store.SharedVisualInputRequest{
		Claim: claim, InputKey: strings.Repeat("b", 64), PolicyFingerprint: "synthetic-policy-fingerprint",
		ModelIdentity: "synthetic-model-v1", LeaseDuration: time.Minute,
	}
}

func TestSharedVisualProducerHandoffAndReadyOwner(t *testing.T) {
	f := storetest.New(t)
	generation := createVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), generation.ID, "synthetic-policy-fingerprint"))
	owner1, attachment1, fence1 := createVisualOwner(t, f, "synthetic-producer")
	owner2, _, fence2 := createVisualOwner(t, f, "synthetic-waiter")
	owner3, attachment3, fence3 := createVisualOwner(t, f, "synthetic-new-owner")
	producer := sharedVisualRequest(claimVisualOwner(t, f, generation.ID, owner1, "revision-1", fence1))
	first, err := f.Store.AcquireSharedVisualInput(t.Context(), producer)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, first.State)
	require.NotEmpty(t, first.ProducerToken)

	waiter := sharedVisualRequest(claimVisualOwner(t, f, generation.ID, owner2, "revision-1", fence2))
	waiting, err := f.Store.AcquireSharedVisualInput(t.Context(), waiter)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputWaiting, waiting.State)
	require.ErrorIs(t, f.Store.RenewVisualWork(t.Context(), waiter.Claim, time.Now().UTC(), time.Minute), store.ErrVisualClaimLost)

	vector := make([]float32, generation.Dimension)
	vector[0] = 0.75
	require.NoError(t, f.Store.RenewSharedVisualProducer(t.Context(), producer, first.ProducerToken))
	publication := prepareSharedOwner(t, f, producer, attachment1)
	// An invalid pending token must roll back the cache write and waiter wake.
	require.ErrorIs(t, f.Store.CommitSharedVisualPublication(t.Context(), producer, first.ProducerToken, vector, publication+"wrong"), store.ErrVisualClaimLost)
	var readyCount int
	require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM visual_shared_inputs WHERE vector_bytes IS NOT NULL").Scan(&readyCount))
	require.Zero(t, readyCount)
	require.NoError(t, f.Store.CommitSharedVisualPublication(t.Context(), producer, first.ProducerToken, vector, publication))
	due, err := f.Store.ListDueVisualWaiters(t.Context(), generation.ID, time.Now().UTC().Add(time.Second), nil, nil, 10)
	require.NoError(t, err)
	assert.Contains(t, due, owner2)

	newOwner := sharedVisualRequest(claimVisualOwner(t, f, generation.ID, owner3, "revision-1", fence3))
	ready, err := f.Store.AcquireSharedVisualInput(t.Context(), newOwner)
	require.NoError(t, err)
	assert.Equal(t, store.SharedVisualInputReady, ready.State)
	assert.Equal(t, vector, ready.Vector)
	native := prepareSharedOwner(t, f, newOwner, attachment3)
	require.NoError(t, f.Store.CommitSharedVisualPublication(t.Context(), newOwner, "", ready.Vector, native))
	page, err := f.Store.ListVisualPublications(t.Context(), generation.ID, store.VisualPublicationFilter{VisibleOnly: true})
	require.NoError(t, err)
	require.Len(t, page.Publications, 2)
	for _, pub := range page.Publications {
		assert.Equal(t, producer.InputKey, pub.SharedInputKey)
	}
	assert.NotEqual(t, publication, native)
	// Context edits revoke one reference. Hard deletion must collect the
	// final vector even if the waiter never had a publication.
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("UPDATE messages SET subject=? WHERE id=?"), "edited", owner1.MessageID)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("DELETE FROM messages WHERE id=?"), owner2.MessageID)
	require.NoError(t, err)
	require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM visual_shared_input_refs").Scan(&readyCount))
	require.Equal(t, 1, readyCount)
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("DELETE FROM messages WHERE id=?"), owner3.MessageID)
	require.NoError(t, err)
	require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM visual_shared_inputs").Scan(&readyCount))
	require.Zero(t, readyCount)
}

func TestSharedVisualProducerRejectsExpiredIncarnation(t *testing.T) {
	f := storetest.New(t)
	generation := createVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), generation.ID, "synthetic-policy-fingerprint"))
	owner1, attachment1, fence1 := createVisualOwner(t, f, "synthetic-old-producer")
	owner2, attachment2, fence2 := createVisualOwner(t, f, "synthetic-successor")
	old := sharedVisualRequest(claimVisualOwner(t, f, generation.ID, owner1, "revision-1", fence1))
	first, err := f.Store.AcquireSharedVisualInput(t.Context(), old)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, first.State)
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`UPDATE visual_shared_inputs SET lease_expires_at=? WHERE generation_id=? AND input_key=?`), time.Now().UTC().Add(-time.Minute), generation.ID, old.InputKey)
	require.NoError(t, err)
	successor := sharedVisualRequest(claimVisualOwner(t, f, generation.ID, owner2, "revision-1", fence2))
	second, err := f.Store.AcquireSharedVisualInput(t.Context(), successor)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, second.State)
	assert.NotEqual(t, first.ProducerToken, second.ProducerToken)
	vector := make([]float32, generation.Dimension)
	require.ErrorIs(t, f.Store.CommitSharedVisualPublication(t.Context(), old, first.ProducerToken, vector, prepareSharedOwner(t, f, old, attachment1)), store.ErrSharedVisualProducerLost)
	require.ErrorIs(t, f.Store.RenewSharedVisualProducer(t.Context(), old, first.ProducerToken), store.ErrSharedVisualProducerLost)
	require.NoError(t, f.Store.CommitSharedVisualPublication(t.Context(), successor, second.ProducerToken, vector, prepareSharedOwner(t, f, successor, attachment2)))
}

func prepareSharedOwner(t *testing.T, f *storetest.Fixture, request store.SharedVisualInputRequest, attachmentID int64) string {
	t.Helper()
	token, err := f.Store.PrepareVisualPublication(t.Context(), store.PreparedVisualPublication{
		Claim: request.Claim, RepresentativeAttachmentID: attachmentID,
		Role: store.AttachmentRoleStandalone, RoleSource: store.AttachmentRoleSourceImporterSemantics,
	})
	require.NoError(t, err)
	return token
}

func TestSharedVisualProducerRecreation(t *testing.T) {
	f := storetest.New(t)
	gen := createVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), gen.ID, "synthetic-policy-fingerprint"))
	owner, attachment, fence := createVisualOwner(t, f, "recreated")
	request := sharedVisualRequest(claimVisualOwner(t, f, gen.ID, owner, "rev", fence))
	first, err := f.Store.AcquireSharedVisualInput(t.Context(), request)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(t.Context(), "DELETE FROM visual_shared_input_refs")
	require.NoError(t, err)
	next, err := f.Store.AcquireSharedVisualInput(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, next.State)
	require.NotEqual(t, first.ProducerToken, next.ProducerToken)
	token := prepareSharedOwner(t, f, request, attachment)
	vector := make([]float32, gen.Dimension)
	require.ErrorIs(t, f.Store.CommitSharedVisualPublication(t.Context(), request, first.ProducerToken, vector, token), store.ErrSharedVisualProducerLost)
	require.ErrorIs(t, f.Store.ReleaseSharedVisualProducer(t.Context(), request, first.ProducerToken), store.ErrSharedVisualProducerLost)
	require.NoError(t, f.Store.ReleaseSharedVisualProducer(t.Context(), request, next.ProducerToken))
	retry, err := f.Store.AcquireSharedVisualInput(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, retry.State)
	require.NotEqual(t, next.ProducerToken, retry.ProducerToken)
	require.Error(t, f.Store.CommitSharedVisualPublication(t.Context(), request, retry.ProducerToken, vector[:1], token))
	require.NoError(t, f.Store.CommitSharedVisualPublication(t.Context(), request, retry.ProducerToken, vector, token))
}

func TestSharedVisualColdOwnerInvisibleBeforeCleanup(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	gen := createVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(ctx, gen.ID, "synthetic-policy-fingerprint"))
	owner, attachment, fence := createVisualOwner(t, f, "policy-owner")
	request := sharedVisualRequest(claimVisualOwner(t, f, gen.ID, owner, "rev", fence))
	entry, err := f.Store.AcquireSharedVisualInput(ctx, request)
	require.NoError(t, err)
	token := prepareSharedOwner(t, f, request, attachment)
	require.NoError(t, f.Store.CommitSharedVisualPublication(ctx, request, entry.ProducerToken, make([]float32, gen.Dimension), token))
	counts, err := f.Store.CountVisualPublications(ctx, gen.ID)
	require.NoError(t, err)
	require.Len(t, counts, 1)
	require.NoError(t, f.Store.SetConversationPolicyOverride(ctx, f.Source.ID, "default-thread", conversationpolicy.Cold))
	counts, err = f.Store.CountVisualPublications(ctx, gen.ID)
	require.NoError(t, err)
	require.Empty(t, counts)
	page, err := f.Store.ListVisualPublications(ctx, gen.ID, store.VisualPublicationFilter{VisibleOnly: true})
	require.NoError(t, err)
	require.Empty(t, page.Publications)
	require.NoError(t, f.Store.ReconcileConversationPolicyMediaProgress(ctx))
	var inputs int
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT count(*) FROM visual_shared_inputs").Scan(&inputs))
	require.Zero(t, inputs)
}

func TestSharedVisualUpgradePreservesUnattributedPublication(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	generation, owner, _ := publishVisualOwner(t, f, "synthetic-legacy")
	before, err := f.Store.GetVisualPublication(ctx, generation.ID, owner)
	require.NoError(t, err)
	// A v71 archive already recorded v12 of the attachment triggers and
	// has no trigger referring to the new publication column.
	for _, trigger := range []struct{ name, table string }{
		{"trg_visual_publication_attachment_insert", "attachments"},
		{"trg_visual_publication_attachment_update", "attachments"},
		{"trg_visual_publication_attachment_delete", "attachments"},
		{"trg_visual_publication_message_content_change", "messages"},
		{"trg_visual_publication_message_body_insert", "message_bodies"},
		{"trg_visual_publication_message_body_update", "message_bodies"},
		{"trg_visual_publication_message_body_delete", "message_bodies"},
	} {
		drop := "DROP TRIGGER " + trigger.name
		if f.Store.IsPostgreSQL() {
			drop += " ON " + trigger.table
		}
		_, err = f.Store.DB().ExecContext(ctx, drop)
		require.NoError(t, err)
	}
	_, err = f.Store.DB().ExecContext(ctx, `UPDATE applied_migrations SET name='message_and_attachment_triggers_v12'
		WHERE name='message_and_attachment_triggers_v13'`)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, "ALTER TABLE visual_publications DROP COLUMN shared_input_key")
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, "UPDATE archive_metadata SET value='71' WHERE key='schema_version'")
	require.NoError(t, err)
	require.NoError(t, f.Store.InitSchemaContext(ctx))
	require.NoError(t, f.Store.ValidateSchemaContext(ctx))
	after, err := f.Store.GetVisualPublication(ctx, generation.ID, owner)
	require.NoError(t, err)
	require.Equal(t, before.CurrentVectorToken, after.CurrentVectorToken)
	require.Equal(t, store.VisualPublicationCurrent, after.State)
	require.Empty(t, after.SharedInputKey)
	var rows int
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT count(*) FROM visual_shared_inputs").Scan(&rows))
	require.Zero(t, rows)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE attachments SET filename=? WHERE message_id=?"), "renamed.png", owner.MessageID)
	require.NoError(t, err)
	assertVisualPublicationState(t, f, generation.ID, owner, store.VisualPublicationStale)
}

func TestSharedVisualRenameFencesPendingProducer(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	gen := createVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(ctx, gen.ID, "synthetic-policy-fingerprint"))
	owner, attachment, fence := createVisualOwner(t, f, "rename-pending")
	request := sharedVisualRequest(claimVisualOwner(t, f, gen.ID, owner, "rev", fence))
	token := prepareSharedOwner(t, f, request, attachment)
	entry, err := f.Store.AcquireSharedVisualInput(ctx, request)
	require.NoError(t, err)
	require.Equal(t, store.SharedVisualInputProducer, entry.State)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE attachments SET filename=? WHERE id=?"), "renamed.png", attachment)
	require.NoError(t, err)
	err = f.Store.CommitSharedVisualPublication(ctx, request, entry.ProducerToken, make([]float32, gen.Dimension), token)
	require.ErrorIs(t, err, store.ErrVisualSourceChanged)
	var rows int
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT count(*) FROM visual_shared_inputs").Scan(&rows))
	require.Zero(t, rows)
}
