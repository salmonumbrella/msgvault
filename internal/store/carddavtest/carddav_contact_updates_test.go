package carddavtest

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/carddavrecord"
	"go.kenn.io/msgvault/internal/store/carddavrepo"
	"go.kenn.io/msgvault/internal/testutil/carddavfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestCardDAVContactUpdates(t *testing.T) {
	for _, action := range []string{"track", "rename", "split", "behind"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			card := func(phone, email, etag string) carddavrecord.RemoteResource {
				c := carddavfixture.RemoteResource(book.CanonicalURL+"ann.vcf", "ann", "Ann", email, etag)
				c.RemoteBody = bytes.Replace(c.RemoteBody, []byte("END:VCARD"), []byte("TEL:tel:"+phone+"\r\nEND:VCARD"), 1)
				c.Phones = []string{phone}
				c.SemanticHash += etag
				return c
			}
			first := card("+12025550101", "old@example.test", "one")
			next := card("+12025550102", "new@example.test", "two")
			apply := func(cards ...carddavrecord.RemoteResource) {
				t.Helper()
				carddavfixture.ApplyParticipantBindingCards(t, st, account, book, cards...)
			}
			apply(first)
			person := carddavfixture.BindingCardPerson(t, st, book, first.Href)
			switch action {
			case "track", "behind":
				_, err := st.SetPersonTrackingContext(ctx, person.ID, true)
				require.NoError(t, err)
			case "rename":
				_, err := st.UpdatePersonDisplayNameContext(ctx, person.ID, person.Revision, new("Local"))
				require.NoError(t, err)
			case "split":
				other := carddavfixture.RemoteResource(book.CanonicalURL+"other.vcf", "other", "Other", "other@example.test", "one")
				_, err := st.EnsureParticipant("old@example.test", "Ann", "example.test")
				require.NoError(t, err)
				apply(other)
				left := carddavfixture.BindingCardPerson(t, st, book, other.Href)
				person = carddavfixture.BindingCardPerson(t, st, book, first.Href)
				merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
					SurvivorID: left.ID, AbsorbedID: person.ID, ExpectedSurvivorRevision: left.Revision, ExpectedAbsorbedRevision: person.Revision,
					IdempotencyKey: "merge", Actor: "test",
				})
				require.NoError(t, err)
				_, err = st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: left.ID, MergeID: merged.Merge.ID, ParticipantIDs: person.ParticipantIDs,
					ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "split", Actor: "test",
				})
				require.NoError(t, err)
			}
			if action == "behind" {
				// Advance the ledger and envelope without updating the profile, as older syncs did.
				next.SemanticHash = first.SemanticHash
				apply(next)
				_, err := st.DB().ExecContext(ctx, `DELETE FROM applied_migrations WHERE name = 'carddav_contact_updates_v1'`)
				require.NoError(t, err)
				require.NoError(t, st.InitSchema())
				books, err := carddavrepo.New(st.Core()).ListAddressBooks(ctx, account.ID)
				require.NoError(t, err)
				require.True(t, books[0].NeedsFullReconcile)
				_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration, SyncRevision: books[0].SyncRevision,
					ReplaceAll: true, CompletesFullReconcile: true, Upserts: []carddavrecord.RemoteResource{next},
				})
				require.NoError(t, err)
			} else {
				apply(next)
			}
			after := carddavfixture.BindingCardPerson(t, st, book, next.Href)
			if action == "behind" {
				require.NoError(t, st.InitSchema())
				books, err := carddavrepo.New(st.Core()).ListAddressBooks(ctx, account.ID)
				require.NoError(t, err)
				assert.False(t, books[0].NeedsFullReconcile)
				apply(next)
				assert.Equal(t, after.Revision, carddavfixture.BindingCardPerson(t, st, book, next.Href).Revision)
			}
			if action == "rename" {
				assert.Equal(t, new("Local"), after.DisplayName)
			}
			points, err := st.ListPersonContactPointsContext(ctx, after.ID, true)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{next.Emails[0], next.Phones[0]}, contactPointValues(points))
		})
	}
}
