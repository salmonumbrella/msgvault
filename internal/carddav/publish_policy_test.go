package carddav

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
)

func newPolicyService(t *testing.T) (*Service, *memoryRemote, store.CardDAVAddressBook) {
	t.Helper()
	st, book := memoryBook(t)
	remote := newMemoryRemote()
	return NewRemoteService(st, remote), remote, book
}

func setPublishPolicy(t *testing.T, svc *Service, bookID int64, policy string) {
	t.Helper()
	require.NoError(t, svc.SetBookRoles(t.Context(), bookID, BookRoles{
		WriteTarget: true, Subscribed: true, LookupSource: true, PublishAll: new(policy == "all"),
	}))
}

func policyPerson(t *testing.T, st *store.Store, name string) *store.Person {
	t.Helper()
	person, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: name, Source: store.ProvenanceUser})
	require.NoError(t, err)
	return person
}

func TestPublishPolicySyncNewPeople(t *testing.T) {
	for _, policy := range []string{"manual", "all"} {
		t.Run(policy, func(t *testing.T) {
			ctx := t.Context()
			svc, remote, book := newPolicyService(t)
			setPublishPolicy(t, svc, book.ID, policy)
			_, err := svc.Sync(ctx, SyncOptions{})
			require.NoError(t, err)
			participant, err := svc.store.EnsureParticipantContext(ctx, "alice@example.com", "Alice", "example.com")
			require.NoError(t, err)
			alice, _, err := svc.store.CreatePersonFromParticipantContext(ctx, participant)
			require.NoError(t, err)
			_, err = svc.Sync(ctx, SyncOptions{})
			require.NoError(t, err)

			if policy == "manual" {
				assert.Zero(t, remote.puts)
				return
			}
			href := book.CanonicalURL + alice.VCardUID
			require.Contains(t, remote.cards, href)
			addProjectedEmail(t, svc.store, alice.ID)
			_, err = svc.Sync(ctx, SyncOptions{})
			require.NoError(t, err)
			assert.Contains(t, string(remote.cards[href]), "alice.updated@example.test")
		})
	}
}

func TestPublishPolicyUnpublishSurvivesSync(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	person := policyPerson(t, svc.store, "Alice")
	never := policyPerson(t, svc.store, "Bob")
	require.NoError(t, svc.UnpublishPerson(ctx, never.ID))
	preview, err := svc.PreviewPublication(ctx, never.ID)
	require.NoError(t, err)
	addProjectedEmail(t, svc.store, never.ID)
	require.ErrorIs(t, svc.PublishReviewedPerson(ctx, never.ID, preview.ApprovalToken), store.ErrCardDAVReviewStale)
	require.NoError(t, svc.PublishPerson(ctx, person.ID))
	require.NoError(t, svc.UnpublishPerson(ctx, person.ID))
	setPublishPolicy(t, svc, book.ID, "all")
	deleted := policyPerson(t, svc.store, "Carol")
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	href := book.CanonicalURL + deleted.VCardUID
	require.Contains(t, remote.cards, href)
	require.NoError(t, remote.Delete(ctx, href, remote.etags[href]))
	for range 2 {
		_, err := svc.Sync(ctx, SyncOptions{})
		require.NoError(t, err)
		assert.Empty(t, remote.cards)
	}
	require.NoError(t, svc.PublishPerson(ctx, person.ID))
	require.NoError(t, svc.PublishPerson(ctx, never.ID))
	require.NoError(t, svc.PublishPerson(ctx, deleted.ID))
	assert.Contains(t, remote.cards, href)
	assert.Equal(t, 5, remote.puts)
	assert.Contains(t, remote.cards, book.CanonicalURL+person.VCardUID)
}

func TestPublishPolicyAcceptRemoteDeletion(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	href := book.CanonicalURL + "alice"
	remote.set(href, conflictCard("alice", "Alice"))

	setPublishPolicy(t, svc, book.ID, "all")
	_, err := svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	resource, err := svc.store.GetCardDAVResourceContext(ctx, book.ID, href)
	require.NoError(t, err)
	require.NotNil(t, resource.PersonID)
	id := *resource.PersonID
	assert.Zero(t, remote.puts, "adoption should not rewrite an unchanged card")
	view, err := svc.PublicationView(ctx, id)
	require.NoError(t, err)
	require.True(t, view.Desired)

	addProjectedEmail(t, svc.store, id)
	require.NoError(t, remote.Delete(ctx, href, remote.etags[href]))
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	conflicts, err := svc.ListConflicts(ctx)
	require.NoError(t, err)
	require.Len(t, conflicts, 1)
	require.True(t, conflicts[0].RemoteTombstone)
	assert.Empty(t, remote.cards)
	require.NoError(t, svc.ResolveConflict(ctx, conflicts[0].ID, ResolutionKeepRemote))
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	_, err = svc.store.GetPersonContext(ctx, id)
	require.NoError(t, err)
	assert.Empty(t, remote.cards)
}

func TestPublishPolicyStopsOnPullFailureAndRetryGate(t *testing.T) {
	svc, remote, book := newPolicyService(t)
	setPublishPolicy(t, svc, book.ID, "all")
	policyPerson(t, svc.store, "Alice")
	policyPerson(t, svc.store, "Bob")
	policyPerson(t, svc.store, "Carol")
	remote.pullErr = errors.New("incomplete target pull")
	_, err := svc.Sync(t.Context(), SyncOptions{})
	require.ErrorIs(t, err, remote.pullErr)
	assert.Zero(t, remote.puts)
	remote.pullErr = nil
	synctest.Test(t, func(t *testing.T) {
		remote.failAfterPuts = 1
		remote.writeErr = &StatusError{StatusCode: http.StatusTooManyRequests, RetryAfter: time.Minute}
		_, err = svc.Sync(t.Context(), SyncOptions{})
		require.ErrorIs(t, err, remote.writeErr)
		assert.Equal(t, 1, remote.failed)
		assert.Equal(t, 1, remote.puts)
		remote.writeErr = nil
		time.Sleep(2 * time.Minute)
		_, err = svc.Sync(t.Context(), SyncOptions{})
		require.NoError(t, err)
		assert.Equal(t, 3, remote.puts)
	})
}

func policySource(t *testing.T, svc *Service) (*Service, *memoryRemote, store.CardDAVAddressBook) {
	t.Helper()
	ctx := t.Context()
	account, books, err := svc.store.ReplaceCardDAVDiscoveryContext(ctx, store.CardDAVDiscoveryInput{
		ConnectionName: "work", BaseURL: "https://work.test", Username: "alice",
		PrincipalURL: "https://work.test/principal/", HomeURL: "https://work.test/books/",
		Books: []store.CardDAVDiscoveredBook{{CanonicalURL: "https://work.test/books/contacts/", CanCreate: new(true)}},
	})
	require.NoError(t, err)
	other := newMemoryRemote()
	source := NewRemoteService(svc.store, other).ForConnection("work", account.ConnectionGeneration)
	require.NoError(t, source.SetBookRoles(ctx, books[0].ID, BookRoles{Subscribed: true, LookupSource: true}))
	return source, other, books[0]
}

func TestPublishPolicyHoldsAmbiguousIdentity(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	setPublishPolicy(t, svc, book.ID, "all")
	first := policyPerson(t, svc.store, "First")
	second := policyPerson(t, svc.store, "Second")
	addProjectedEmail(t, svc.store, first.ID)
	addProjectedEmail(t, svc.store, second.ID)
	blocked := policyPerson(t, svc.store, "Review")
	appendInferenceReviewNote(t, svc.store, blocked.ID, "Needs review")
	ready := policyPerson(t, svc.store, "Ready")
	remote.set(book.CanonicalURL+"shared", conflictCardWithEmail("shared", "Shared", "alice.updated@example.test"))
	_, err := svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, remote.puts)
	assert.Contains(t, remote.cards, book.CanonicalURL+ready.VCardUID)
}

func TestPublishPolicyHoldsConflictInAnotherBook(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	setPublishPolicy(t, svc, book.ID, "all")
	source, other, work := policySource(t, svc)
	href := work.CanonicalURL + "alice"
	other.set(href, conflictCard("alice", "Alice"))
	_, err := source.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	resource, err := svc.store.GetCardDAVResourceContext(ctx, work.ID, href)
	require.NoError(t, err)
	require.NotNil(t, resource.PersonID)
	id := *resource.PersonID
	addProjectedEmail(t, svc.store, id)
	require.NoError(t, other.Delete(ctx, href, other.etags[href]))
	_, err = source.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	conflicts, err := source.ListConflicts(ctx)
	require.NoError(t, err)
	require.Len(t, conflicts, 1)
	ready := policyPerson(t, svc.store, "Ready")
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	require.Len(t, remote.cards, 1)
	assert.Contains(t, remote.cards, book.CanonicalURL+ready.VCardUID)

	require.NoError(t, source.ResolveConflict(ctx, conflicts[0].ID, ResolutionKeepRemote))
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, 2, remote.puts, "accepting deletion outside the target must not opt out")
}

func TestPublishPolicyReconcilesSourceChanges(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	setPublishPolicy(t, svc, book.ID, "all")
	source, other, work := policySource(t, svc)
	href := work.CanonicalURL + "alice"
	for i, name := range []string{"Alice", "Alice Updated", "Alice Again", "Alice Manual"} {
		if i == 3 {
			setPublishPolicy(t, svc, book.ID, "manual")
		}
		other.set(href, conflictCard("alice", name))
		_, err := source.Sync(ctx, SyncOptions{})
		require.NoError(t, err)
		_, err = svc.Sync(ctx, SyncOptions{})
		require.NoError(t, err)
		require.Len(t, remote.cards, 1)
		for _, body := range remote.cards {
			assert.Contains(t, string(body), "FN:"+name+"\r\n")
		}
	}
}

type slowPolicyRemote struct {
	*memoryRemote

	delay func()
}

func (r slowPolicyRemote) Put(ctx context.Context, href string, body []byte, etag string, create bool) error {
	r.delay()
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.memoryRemote.Put(ctx, href, body, etag, create)
}

func TestPublishPolicyPerPersonTimeout(t *testing.T) {
	svc, remote, book := newPolicyService(t)
	setPublishPolicy(t, svc, book.ID, "all")
	policyPerson(t, svc.store, "First")
	policyPerson(t, svc.store, "Second")
	synctest.Test(t, func(t *testing.T) {
		svc.remote = slowPolicyRemote{remote, func() { time.Sleep(40 * time.Second) }}
		_, err := svc.Sync(t.Context(), SyncOptions{})
		require.NoError(t, err)
		assert.Equal(t, 2, remote.puts)
	})
}

func TestPublishPolicySkipsAmbiguousAndGroupCards(t *testing.T) {
	ctx := t.Context()
	svc, remote, book := newPolicyService(t)
	groupHref := book.CanonicalURL + "group"
	first := book.CanonicalURL + "first"
	duplicate := conflictCard("10000000-0000-4000-8000-000000000001", "Duplicate")
	remote.set(first, duplicate)
	remote.set(groupHref, conflictCard("group", "Family"))
	_, err := svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	remote.set(book.CanonicalURL+"second", duplicate)
	_, err = svc.Sync(ctx, SyncOptions{})
	require.NoError(t, err)
	resource, err := svc.store.GetCardDAVResourceContext(ctx, book.ID, first)
	require.NoError(t, err)
	require.NotNil(t, resource.PersonID)
	_, err = svc.store.GetCardDAVResourceForPersonContext(ctx, book.ID, *resource.PersonID)
	require.ErrorIs(t, err, store.ErrCardDAVResourceAmbiguous)
	// A legacy mapping can still hold a group, even though new pulls filter them.
	group := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:group\r\nFN:Family\r\nKIND:group\r\nEND:VCARD\r\n")
	update, err := svc.store.DB().ExecContext(ctx, svc.store.Rebind(`UPDATE carddav_resources SET remote_body = ? WHERE href = ?`), group, groupHref)
	require.NoError(t, err)
	affected, err := update.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), affected)
	setPublishPolicy(t, svc, book.ID, "all")
	require.NoError(t, svc.publishEveryone(ctx, book.ID))
	assert.Zero(t, remote.puts)
	ids, err := svc.store.ListCardDAVPublicationPersonIDsContext(ctx, book.AccountID)
	require.NoError(t, err)
	assert.Empty(t, ids)
}

func TestPublishPolicyAcceptUnpublishedRemoteDeletion(t *testing.T) {
	for _, target := range []bool{true, false} {
		name := "other book"
		if target {
			name = "write target"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			svc, remote, book := newPolicyService(t)
			setPublishPolicy(t, svc, book.ID, "manual")
			source, other, work := svc, remote, book
			if !target {
				source, other, work = policySource(t, svc)
			}
			href := work.CanonicalURL + "alice"
			other.set(href, conflictCard("alice", "Alice"))
			_, err := source.Sync(ctx, SyncOptions{})
			require.NoError(t, err)
			resource, err := svc.store.GetCardDAVResourceContext(ctx, work.ID, href)
			require.NoError(t, err)
			require.NotNil(t, resource.PersonID)
			id := *resource.PersonID
			addProjectedEmail(t, svc.store, id)
			require.NoError(t, other.Delete(ctx, href, other.etags[href]))
			_, err = source.Sync(ctx, SyncOptions{})
			require.NoError(t, err)
			conflicts, err := source.ListConflicts(ctx)
			require.NoError(t, err)
			require.Len(t, conflicts, 1)
			require.True(t, conflicts[0].RemoteTombstone)
			require.NoError(t, source.ResolveConflict(ctx, conflicts[0].ID, ResolutionKeepRemote))
			setPublishPolicy(t, svc, book.ID, "all")
			_, err = svc.Sync(ctx, SyncOptions{})
			require.NoError(t, err)
			_, err = svc.store.GetPersonContext(ctx, id)
			require.NoError(t, err)
			if target {
				assert.Empty(t, remote.cards)
			} else {
				assert.Len(t, remote.cards, 1)
			}
		})
	}
}
