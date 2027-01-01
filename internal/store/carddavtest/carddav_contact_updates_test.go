package carddavtest

import (
	"bytes"
	"slices"
	"strings"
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
	for _, action := range []string{"track", "edited", "named", "removed email then delete", "rename", "attached rename", "tag",
		"behind published", "behind attached", "behind name", "behind added email", "behind removed email", "short number"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			card := func(phone, email, etag string) carddavrecord.RemoteResource {
				c := carddavfixture.RemoteResource(book.CanonicalURL+"ann.vcf", "ann", "Ann", email, etag)
				c.RemoteBody = bytes.Replace(c.RemoteBody, []byte("END:VCARD"), []byte("TEL:tel:"+phone+"\r\nADR:;;"+etag+";;;;\r\nEND:VCARD"), 1)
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
			behind := strings.HasPrefix(action, "behind")
			switch action {
			case "named":
				archivedPhonePerson(t, st, new("Local"))
				first = card("+12025550100", "old@example.test", "one")
			case "behind attached", "attached rename":
				archivedPhonePerson(t, st, nil)
				first = card("+12025550100", "old@example.test", "one")
			case "behind name":
				next = first
				next.RemoteBody = bytes.Replace(first.RemoteBody, []byte("FN:Ann"), []byte("FN:Ann New"), 1)
				next.DisplayName, next.RemoteETag = "Ann New", "two"
			case "behind removed email", "removed email then delete":
				next = card("+12025550102", first.Emails[0], "two")
			case "short number":
				first = phoneCard(book, "ann", "12345")
			}
			apply(first)
			person := carddavfixture.BindingCardPerson(t, st, book, first.Href)
			want := []string{next.Emails[0], next.Phones[0]}
			if action == "track" || behind {
				_, err := st.SetPersonTrackingContext(ctx, person.ID, true)
				require.NoError(t, err)
			}
			var typed *store.PersonAddress
			var named store.PersonProfile
			switch action {
			case "named":
				// The match supplied only an address, even when its phone and email change.
				named = storetest.MustPersonSnapshot(t, st, person.ID).Profile
				want = contactPointValues(named.ContactPoints)
			case "edited":
				typed = typedAddress(t, st, person.ID)
			case "behind published":
				publication, err := st.PrepareCardDAVPublicationContext(ctx, store.CardDAVPublicationPlan{
					PersonID: person.ID, Desired: true, AddressBookID: book.ID, Href: first.Href,
					OutgoingBody: first.RemoteBody, OutgoingSemanticHash: first.SemanticHash,
					LocalHash: storetest.MustPersonSnapshot(t, st, person.ID).Fingerprint,
				})
				require.NoError(t, err)
				require.True(t, publication.Noop)
				want = []string{first.Emails[0], first.Phones[0]}
			case "behind added email":
				_, err := st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{
					AddressKind: store.ContactAddressEmail, OriginalValue: "local@example.test", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
				})
				require.NoError(t, err)
				want = append(want, "local@example.test")
			case "behind removed email", "removed email then delete":
				points, err := st.ListPersonContactPointsContext(ctx, person.ID, true)
				require.NoError(t, err)
				for _, point := range points {
					if point.AddressKind == store.ContactAddressEmail {
						require.NoError(t, st.SupersedePersonContactPointContext(ctx, person.ID, point.Envelope.ID, nil))
					}
				}
				want = next.Phones
			case "tag":
				_, err := st.AddPersonCategoryContext(ctx, person.ID, store.PersonCategoryInput{
					OriginalValue: "Friends", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
				})
				require.NoError(t, err)
				apply(card("+12025550103", first.Emails[0], "tagged"))
				points, err := st.ListPersonContactPointsContext(ctx, person.ID, true)
				require.NoError(t, err)
				assert.ElementsMatch(t, []string{first.Emails[0], "+12025550103"}, contactPointValues(points))
				mapped, err := carddavrepo.New(st.Core()).GetResource(ctx, book.ID, first.Href)
				require.NoError(t, err)
				require.Equal(t, storetest.MustPersonSnapshot(t, st, person.ID).Fingerprint, mapped.LocalHash)
			case "rename", "attached rename":
				_, err := st.UpdatePersonDisplayNameContext(ctx, person.ID, person.Revision, new("Local"))
				require.NoError(t, err)
			}
			if behind {
				// Advance the ledger and envelope without updating the profile, as older syncs did.
				next.SemanticHash = first.SemanticHash
				apply(next)
			}
			full := func(c carddavrecord.RemoteResource) int {
				t.Helper()
				result, err := st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration, SyncRevision: carddavfixture.CurrentBook(t, st, book).SyncRevision,
					ReplaceAll: true, CompletesFullReconcile: true, Upserts: []carddavrecord.RemoteResource{c},
				})
				require.NoError(t, err)
				return result.Updated
			}
			if behind || action == "short number" {
				_, err := st.DB().ExecContext(ctx, `DELETE FROM applied_migrations WHERE name = 'carddav_contact_updates_v1'`)
				require.NoError(t, err)
				require.NoError(t, st.InitSchema())
				require.True(t, carddavfixture.CurrentBook(t, st, book).NeedsFullReconcile)
				if !behind {
					assert.Zero(t, full(first))
					assert.Equal(t, person.Revision, carddavfixture.BindingCardPerson(t, st, book, first.Href).Revision)
					return
				}
				full(next)
			} else {
				apply(next)
			}
			after := carddavfixture.BindingCardPerson(t, st, book, next.Href)
			if behind {
				require.NoError(t, st.InitSchema())
				assert.False(t, carddavfixture.CurrentBook(t, st, book).NeedsFullReconcile)
			}
			if action == "behind name" {
				assert.Equal(t, new(next.DisplayName), after.DisplayName)
				names, err := st.ListPersonNamesContext(ctx, after.ID, true)
				require.NoError(t, err)
				require.Len(t, names, 1)
				assert.Equal(t, new(next.DisplayName), names[0].Formatted)
			}
			if !behind {
				profile := storetest.MustPersonSnapshot(t, st, after.ID).Profile
				if action == "named" {
					assert.Equal(t, named.Names, profile.Names)
				}
				addresses := profile.Addresses
				if typed != nil {
					require.Contains(t, addresses, *typed)
					addresses = slices.DeleteFunc(addresses, func(a store.PersonAddress) bool { return a.Envelope.ID == typed.Envelope.ID })
				}
				require.Len(t, addresses, 1)
				assert.Equal(t, new("two"), addresses[0].StreetAddress)
				conflicts, err := carddavrepo.New(st.Core()).ListConflicts(ctx, true, carddavrecord.AllAccounts)
				require.NoError(t, err)
				assert.Empty(t, conflicts)
			}
			if action == "named" || strings.HasSuffix(action, "rename") {
				assert.Equal(t, new("Local"), after.DisplayName)
			}
			points, err := st.ListPersonContactPointsContext(ctx, after.ID, true)
			require.NoError(t, err)
			assert.ElementsMatch(t, want, contactPointValues(points))
			if action == "tag" || action == "removed email then delete" {
				checkTags := func() {
					t.Helper()
					if action != "tag" {
						return
					}
					tags, err := st.ListPersonCategoriesContext(ctx, person.ID, true)
					require.NoError(t, err)
					require.Len(t, tags, 1)
					assert.Equal(t, "Friends", tags[0].OriginalValue)
				}
				checkTags()
				_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: carddavfixture.CurrentBook(t, st, book).SyncRevision, RemovedHrefs: []string{first.Href},
				})
				require.NoError(t, err)
				_, err = st.GetPersonContext(ctx, person.ID)
				require.NoError(t, err)
				checkTags()
			}
		})
	}
}

func TestCardDAVSplitAfterMergedUpdates(t *testing.T) {
	for _, mode := range []string{"sync", "catch-up"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			repo := carddavrepo.New(st.Core())
			cards := func(version string) []carddavrecord.RemoteResource {
				pair := []carddavrecord.RemoteResource{phoneCard(book, "ann", "+1202555010"+version), phoneCard(book, "bea", "+1202555020"+version)}
				for i := range pair {
					c := &pair[i]
					c.RemoteETag = version
					c.SemanticHash += version
					c.DisplayName = c.RemoteUID + version
					c.RemoteBody = bytes.Replace(c.RemoteBody, []byte("Alex Example"), []byte(c.DisplayName+"\r\nADR:;;"+c.DisplayName+";;;;"), 1)
				}
				return pair
			}
			apply := func(pair []carddavrecord.RemoteResource) {
				t.Helper()
				carddavfixture.ApplyParticipantBindingCards(t, st, account, book, pair...)
			}
			first := cards("1")
			_, err := st.EnsureParticipantByPhone(ctx, first[0].Phones[0], "", "imessage")
			require.NoError(t, err)
			apply(first)
			ann := carddavfixture.BindingCardPerson(t, st, book, first[0].Href)
			bea := carddavfixture.BindingCardPerson(t, st, book, first[1].Href)
			merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
				SurvivorID: bea.ID, AbsorbedID: ann.ID,
				ExpectedSurvivorRevision: bea.Revision, ExpectedAbsorbedRevision: ann.Revision,
				IdempotencyKey: "merge", Actor: "test",
			})
			require.NoError(t, err)
			next := cards("2")
			if mode == "catch-up" {
				for i := range next {
					next[i].SemanticHash = first[i].SemanticHash
				}
				apply(next)
				_, err = st.DB().ExecContext(ctx, `DELETE FROM applied_migrations WHERE name = 'carddav_contact_updates_v1'`)
				require.NoError(t, err)
				require.NoError(t, st.InitSchema())
				books, err := repo.ListAddressBooks(ctx, account.ID)
				require.NoError(t, err)
				require.True(t, books[0].NeedsFullReconcile)
				_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration, SyncRevision: books[0].SyncRevision,
					ReplaceAll: true, CompletesFullReconcile: true, Upserts: next,
				})
				require.NoError(t, err)
			} else {
				apply(next)
			}
			bea = carddavfixture.BindingCardPerson(t, st, book, first[1].Href)
			_, err = st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
				SourcePersonID: bea.ID, MergeID: merged.Merge.ID, ParticipantIDs: ann.ParticipantIDs,
				ExpectedSourceRevision: bea.Revision, IdempotencyKey: "split", Actor: "test",
			})
			require.NoError(t, err)
			check := func(pair []carddavrecord.RemoteResource) {
				t.Helper()
				for _, c := range pair {
					person := carddavfixture.BindingCardPerson(t, st, book, c.Href)
					points, err := st.ListPersonContactPointsContext(ctx, person.ID, true)
					require.NoError(t, err)
					assert.Equal(t, c.Phones, contactPointValues(points))
					addresses := storetest.MustPersonSnapshot(t, st, person.ID).Profile.Addresses
					require.Len(t, addresses, 1)
					assert.Equal(t, &c.DisplayName, addresses[0].StreetAddress)
					names, err := st.ListPersonNamesContext(ctx, person.ID, true)
					require.NoError(t, err)
					if assert.Len(t, names, 1) {
						assert.Equal(t, new(c.DisplayName), names[0].Formatted)
					}
				}
				conflicts, err := repo.ListConflicts(ctx, true, carddavrecord.AllAccounts)
				require.NoError(t, err)
				assert.Empty(t, conflicts)
			}
			check(next)
			last := cards("3")
			apply(last)
			check(last)
		})
	}
}
