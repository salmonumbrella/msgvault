package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/carddav"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func selectLocalPerson(t *testing.T, st *store.Store, id int64) {
	t.Helper()
	require.NoError(t, st.ReviewCardDAVExport(t.Context(), id, true, func(*store.PersonVCardSnapshot, int64) error { return nil }))
}

func exportedIDs(t *testing.T, st *store.Store, uids ...string) []int64 {
	t.Helper()
	var ids []int64
	require.NoError(t, st.VisitCardDAVExports(t.Context(), uids, func(_ string, snap *store.PersonVCardSnapshot) error {
		var id int64
		if snap != nil {
			id = snap.Profile.Person.ID
		}
		ids = append(ids, id)
		return nil
	}))
	return ids
}

func TestCardDAVServeArchiveUpgrade(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	id := insertPerson(t, st, "canonical", "Example")
	for _, stmt := range []string{"DROP TABLE carddav_book_changes", "DROP TABLE carddav_book_clock", "DROP TABLE carddav_devices", "DROP TABLE carddav_exports", "UPDATE archive_metadata SET value='71' WHERE key='schema_version'"} {
		_, err := st.DB().ExecContext(ctx, stmt)
		require.NoError(t, err)
	}
	require.NoError(t, st.InitSchemaUnlessCurrentContext(ctx))
	ids, err := st.CardDAVDevices(ctx)
	require.NoError(t, err)
	assert.Empty(t, ids)
	assert.Empty(t, exportedIDs(t, st))
	selectLocalPerson(t, st, id)
	device, password, err := st.IssueCardDAVDevice(ctx)
	require.NoError(t, err)
	var digest string
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT password_digest FROM carddav_devices").Scan(&digest))
	assert.NotEqual(t, password, digest)
	// Upgrade a populated version 72 archive through ordinary daemon startup.
	held := insertPerson(t, st, "held", "Hidden")
	selectLocalPerson(t, st, held)
	_, err = st.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{PersonID: held, Text: "Review", Source: store.ProvenanceExtraction})
	require.NoError(t, err)
	for _, stmt := range []string{"DROP TABLE carddav_book_changes", "DROP TABLE carddav_book_clock", "UPDATE archive_metadata SET value='72' WHERE key='schema_version'"} {
		_, err = st.DB().ExecContext(ctx, stmt)
		require.NoError(t, err)
	}
	finish, err := st.PrepareSchemaForDaemonContext(ctx)
	require.NoError(t, err)
	if finish != nil {
		require.NoError(t, finish(ctx))
	}
	token, changes := localChanges(t, st, "")
	assert.Equal(t, map[string]bool{"canonical": true}, changes)
	require.NoError(t, st.InitSchemaUnlessCurrentContext(ctx))
	again, changes := localChanges(t, st, token)
	assert.Equal(t, token, again)
	assert.Empty(t, changes)
	ok, err := st.AuthenticateCardDAVDevice(ctx, device, password)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []int64{id}, exportedIDs(t, st))
	require.NoError(t, st.DeletePersonContext(ctx, id, 1))
	assert.Empty(t, exportedIDs(t, st))
}

func TestCardDAVServeCanonicalNamespace(t *testing.T) {
	st := testutil.NewTestStore(t)
	books := discoverTwoCardDAVBooks(t, st)
	a := insertPerson(t, st, "canonical", "One")
	b := insertPerson(t, st, "other", "Two")
	bindCardDAVResource(t, st, books[0], b, "canonical")
	bindCardDAVResource(t, st, books[1], b, boundRemoteUID)
	selectLocalPerson(t, st, b)
	assert.Equal(t, []int64{0, 0}, exportedIDs(t, st, "canonical", boundRemoteUID))
	selectLocalPerson(t, st, a)
	assert.Equal(t, []int64{a, 0, b}, exportedIDs(t, st, "canonical", boundRemoteUID, "other"))
	_, err := st.GetPersonByUIDContext(t.Context(), "canonical")
	assert.ErrorIs(t, err, store.ErrPersonUIDAmbiguous)
}

func TestCardDAVServeMergeAndSplit(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	survivor := mustPromotedPerson(ctx, t, st, "survivor@example.com", "Survivor")
	absorbed := mustPromotedPerson(ctx, t, st, "absorbed@example.com", "Absorbed")
	selectLocalPerson(t, st, absorbed.ID)
	req := store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		IdempotencyKey: "merge-dav", Actor: "test",
	}
	_, err := st.MergePersonsContext(ctx, req)
	require.ErrorIs(t, err, store.ErrPersonCardDAVPublished)
	assert.Equal(t, []int64{absorbed.ID, 0}, exportedIDs(t, st, absorbed.VCardUID, survivor.VCardUID))
	selectLocalPerson(t, st, survivor.ID)
	before, _ := localChanges(t, st, "")
	merged, err := st.MergePersonsContext(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, []int64{survivor.ID}, exportedIDs(t, st, absorbed.VCardUID))
	assert.Equal(t, []int64{survivor.ID}, exportedIDs(t, st))
	after, changes := localChanges(t, st, before)
	assert.Contains(t, changes, absorbed.VCardUID)
	assert.False(t, changes[absorbed.VCardUID])
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
		SourcePersonID: survivor.ID, MergeID: merged.Merge.ID, ParticipantIDs: absorbed.ParticipantIDs,
		ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "split-dav", Actor: "test",
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{0, 0}, exportedIDs(t, st, absorbed.VCardUID, split.NewPerson.VCardUID))
	_, changes = localChanges(t, st, after)
	assert.NotContains(t, changes, absorbed.VCardUID)
	assert.NotContains(t, changes, split.NewPerson.VCardUID)
}

func TestCardDAVServeConcurrentInferenceChange(t *testing.T) {
	st := testutil.NewTestStore(t)
	if !st.IsPostgreSQL() {
		t.Skip("requires PostgreSQL repeatable-read conflicts")
	}
	id := insertPerson(t, st, "concurrent", "Example")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	waiting, resume := make(chan struct{}), make(chan struct{})
	st.SetCardDAVPublicationReviewBeforePersonLockHookForTest(func() {
		close(waiting)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	done := make(chan error, 1)
	go func() {
		done <- st.ReviewCardDAVExport(ctx, id, true, func(_ *store.PersonVCardSnapshot, rev int64) error {
			if rev != 0 {
				return store.ErrCardDAVReviewStale
			}
			return nil
		})
	}()
	select {
	case <-waiting:
	case err := <-done:
		require.FailNow(t, "approval returned before lock", "%v", err)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	_, err := st.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{PersonID: id, Text: "New inferred detail", Source: store.ProvenanceExtraction})
	close(resume)
	approvalErr := <-done
	require.NoError(t, err)
	require.ErrorIs(t, approvalErr, store.ErrCardDAVReviewStale)
	assert.Empty(t, exportedIDs(t, st))
}

func localChanges(t *testing.T, st *store.Store, token string) (string, map[string]bool) {
	t.Helper()
	changes := map[string]bool{}
	next, more, err := st.VisitCardDAVChanges(t.Context(), "device", token, 0, true, func(uid, _ string, snap *store.PersonVCardSnapshot) error {
		assert.NotContains(t, changes, uid)
		changes[uid] = snap != nil
		return nil
	})
	require.NoError(t, err)
	require.False(t, more)
	return next, changes
}

func TestCardDAVServeDependentChanges(t *testing.T) {
	ctx := t.Context()
	f := newVCardProjectionFixture(t)
	st := f.store
	primary, err := st.SetPrimaryEmploymentContext(ctx, f.employment.ID, f.employment.Revision)
	require.NoError(t, err)
	selectLocalPerson(t, st, f.person.ID)
	token, _ := localChanges(t, st, "")
	_, err = st.SetPrimaryEmploymentContext(ctx, primary.ID, primary.Revision)
	require.NoError(t, err)
	input := personTextDefinition("unused_probe")
	input.UniversalID = "test-unused-probe"
	input.VCardProperty = new("X-UNUSED-PROBE")
	_, err = st.CreateAttributeDefinitionContext(ctx, input)
	require.NoError(t, err)
	same, changes := localChanges(t, st, token)
	assert.Empty(t, changes)
	assert.Equal(t, token, same)
	_, err = st.ReplaceOrganizationContext(ctx, f.organization.ID, f.organization.Revision, store.OrganizationInput{Name: "New Employer", Kind: store.OrganizationKindCompany}, false)
	require.NoError(t, err)
	_, changes = localChanges(t, st, token)
	assert.Equal(t, map[string]bool{f.person.VCardUID: true}, changes)
}

func TestCardDAVServeConcurrentBookChange(t *testing.T) {
	st := testutil.NewTestStore(t)
	if !st.IsPostgreSQL() {
		t.Skip("requires PostgreSQL repeatable-read conflicts")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	a := insertPerson(t, st, "a", "First")
	b := insertPerson(t, st, "b", "Second")
	selectLocalPerson(t, st, b)
	before, _ := localChanges(t, st, "")
	preview, err := carddav.ReviewExport(ctx, st, a, false, "")
	require.NoError(t, err)
	waiting, resume := make(chan struct{}), make(chan struct{})
	st.SetCardDAVPublicationReviewBeforePersonLockHookForTest(sync.OnceFunc(func() {
		close(waiting)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}))
	done := make(chan error, 1)
	go func() { _, err := carddav.ReviewExport(ctx, st, a, true, preview.ApprovalToken); done <- err }()
	select {
	case <-waiting:
	case err := <-done:
		require.FailNow(t, "approval returned before lock", "%v", err)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	_, err = st.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{PersonID: b, Text: "Changed", Source: store.ProvenanceUser})
	middle, changes := localChanges(t, st, before)
	close(resume)
	approvalErr := <-done
	require.NoError(t, err)
	require.NoError(t, approvalErr)
	assert.Equal(t, map[string]bool{"b": true}, changes)
	_, changes = localChanges(t, st, middle)
	assert.Equal(t, map[string]bool{"a": true}, changes)
}
