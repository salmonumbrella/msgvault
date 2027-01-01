package carddavtest

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/carddavrecord"
	"go.kenn.io/msgvault/internal/store/carddavrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/carddavfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/vcard"
)

func addressCard(book carddavrecord.AddressBook, uid, street string) carddavrecord.RemoteResource {
	card := carddavfixture.RemoteResource(book.CanonicalURL+uid+".vcf", uid, "Ada", uid+"@example.com", `"one"`)
	if street != "" {
		card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;;"+street+";;;;\r\nEND:VCARD"), 1)
	}
	return card
}

func typedAddress(t *testing.T, st *store.Store, id int64) *store.PersonAddress {
	t.Helper()
	row, err := st.AddPersonAddressContext(t.Context(), id, store.PersonAddressInput{
		AddressKind: store.PersonAddressPostal, StreetAddress: new("Lane"),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	return row
}

func TestImportedDetailLifeCycle(t *testing.T) {
	fixtures := map[string]func(*testing.T){
		"person_addresses": addressLifeCycle,
	}
	for table, exercise := range fixtures {
		t.Run(table, exercise)
	}
}

func addressLifeCycle(t *testing.T) {
	t.Helper()
	for _, action := range []string{"change", "remove line", "move", "delete card", "remove book", "ignore book", "lookup only"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			card := addressCard(book, "ada", "Road")
			apply := func() { t.Helper(); carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card) }
			apply()
			id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
			typed := typedAddress(t, st, id)
			profile := func() store.PersonProfile { return storetest.MustPersonSnapshot(t, st, id).Profile }
			before := profile()
			require.Len(t, before.Addresses, 2)
			imported := before.Addresses[0]
			require.Equal(t, new("Road"), imported.StreetAddress)
			apply()
			require.Equal(t, before, profile())
			switch action {
			case "change", "remove line":
				// Publication lets the card continue to update a locally edited profile.
				card = publishCardDAVResource(t, st, book, card)
				require.Equal(t, 2, bytes.Count(card.RemoteBody, []byte("ADR:")))
				replacement := "ADR:;;Path;;;;\r\n"
				if action == "remove line" {
					replacement = ""
				}
				card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("ADR:;;Road;;;;\r\n"), []byte(replacement), 1)
				card.SemanticHash, card.RemoteETag = "changed", `"two"`
				conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, book.ID, card.Href, card)
				require.NoError(t, err)
				require.False(t, conflict)
				apply()
			case "move":
				card.PreviousHref, card.Href = card.Href, book.CanonicalURL+"new.vcf"
				apply()
			case "delete card":
				publishCardDAVResource(t, st, book, card)
				_, err := st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: book.SyncRevision + 2, RemovedHrefs: []string{card.Href},
				})
				require.NoError(t, err)
			case "remove book":
				discovery := carddavfixture.RoleDiscovery()
				discovery.Books = discovery.Books[1:]
				_, _, err := st.ReplaceCardDAVDiscoveryContext(ctx, discovery)
				require.NoError(t, err)
			default:
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsLookupSource: action == "lookup only"}, nil))
			}
			after := profile()
			require.Contains(t, after.Addresses, *typed)
			if action == "move" || action == "change" {
				require.Len(t, after.Addresses, 2)
				for _, row := range after.Addresses {
					if row.Envelope.Source == store.ProvenanceUser {
						continue
					}
					assert.Equal(t, &card.Href, row.Envelope.SourceResourceUID)
					if action == "change" {
						assert.Equal(t, new("Path"), row.StreetAddress)
						assert.NotEqual(t, imported.Envelope.ID, row.Envelope.ID)
					} else {
						assert.Equal(t, imported.Envelope.ID, row.Envelope.ID)
					}
				}
			} else {
				assert.Len(t, after.Addresses, 1)
				assert.Greater(t, after.Person.Revision, before.Person.Revision)
				assert.Equal(t, before.ContactPoints, after.ContactPoints)
				assert.Equal(t, before.Names, after.Names)
				assert.Equal(t, before.Person.DisplayName, after.Person.DisplayName)
			}
		})
	}
}

func TestCardDAVImportedAddressSkipsUnread(t *testing.T) {
	st, account, book := storetest.NewCardDAVStore(t)
	card := addressCard(book, "ada", "Lane")
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;;;;;;\r\nADR;LABEL=Office:;;;;;;\r\nEND:VCARD"), 1)
	carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
	id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
	rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
	require.Len(t, rows, 2)
	assert.Equal(t, new("Lane"), rows[0].StreetAddress)
	assert.Equal(t, new("Office"), rows[1].FreeText)
	assert.Equal(t, ";;;;;;", rows[1].OriginalValue)
}

func TestCardDAVImportedAddressPublication(t *testing.T) {
	for _, owner := range []string{"typed", "equal"} {
		t.Run(owner, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			card := addressCard(book, "ada", "")
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
			typedAddress(t, st, id)
			card = publishCardDAVResource(t, st, book, card)
			require.Contains(t, string(card.RemoteBody), "Lane")
			if owner == "equal" {
				card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;; Lane ;;;;\r\nEND:VCARD"), 1)
			} else {
				card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("Lane"), []byte("Road"), 1)
			}
			card.SemanticHash, card.RemoteETag = "changed", `"two"`
			conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, book.ID, card.Href, card)
			require.NoError(t, err)
			if owner == "typed" {
				assert.True(t, conflict)
				return
			}
			require.False(t, conflict)
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
			require.Len(t, rows, 1)
			assert.Equal(t, store.ProvenanceUser, rows[0].Envelope.Source)
			assert.Equal(t, new("Lane"), rows[0].StreetAddress)
		})
	}
}

func TestCardDAVImportedAddressesAcrossBooks(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	books := discoverTwoCardDAVBooks(t, st)
	account, err := carddavrepo.New(st.Core()).GetAccountForBook(ctx, books[0].ID)
	require.NoError(t, err)
	var people []*store.Person
	for i, street := range []string{"Lane", "Road"} {
		book := books[i]
		require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: true, IsWriteTarget: i == 0}, nil))
		card := addressCard(book, street, street)
		carddavfixture.ApplyParticipantBindingCards(t, st, *account, book, card)
		people = append(people, carddavfixture.BindingCardPerson(t, st, book, card.Href))
	}
	left, right := people[0], people[1]
	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: left.ID, AbsorbedID: right.ID,
		ExpectedSurvivorRevision: left.Revision, ExpectedAbsorbedRevision: right.Revision, IdempotencyKey: "merge", Actor: "test"})
	require.NoError(t, err)
	card := publishCardDAVResource(t, st, books[0], addressCard(books[0], "Lane", "Lane"))
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte(";;Lane;"), []byte(";;Path;"), 1)
	card.SemanticHash, card.RemoteETag = "changed", `"two"`
	carddavfixture.ApplyParticipantBindingCards(t, st, *account, books[0], card)
	rows := storetest.MustPersonSnapshot(t, st, left.ID).Profile.Addresses
	require.Len(t, rows, 2)
	assert.ElementsMatch(t, []string{"Path", "Road"}, []string{*rows[0].StreetAddress, *rows[1].StreetAddress})
}

func TestCardDAVImportedAddressUpgrade(t *testing.T) {
	for _, state := range []string{"untouched", "renamed", "published", "conflict", "pending", "removed", "structured name", "equal"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			repo := carddavrepo.New(st.Core())
			card := addressCard(book, "ada", "")
			if state == "structured name" {
				card.RemoteBody = []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:ada\r\nN:;Ada;;;\r\nEND:VCARD\r\n")
				card.Emails = nil
			}
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			person := carddavfixture.BindingCardPerson(t, st, book, card.Href)
			id := person.ID
			switch state {
			case "renamed":
				_, err := st.UpdatePersonDisplayNameContext(ctx, id, person.Revision, new("Local"))
				require.NoError(t, err)
			case "published":
				card = publishCardDAVResource(t, st, book, card)
			case "removed":
				row := typedAddress(t, st, id)
				card = publishCardDAVResource(t, st, book, card)
				require.NoError(t, st.SupersedePersonAddressContext(ctx, id, row.Envelope.ID, nil))
			case "equal":
				typedAddress(t, st, id)
			case "conflict":
				carddavfixture.RecordBindingConflict(t, st, book.ID, card, id, card.RemoteBody)
			case "pending":
				_, err := st.PrepareCardDAVPublicationContext(ctx, store.CardDAVPublicationPlan{
					PersonID: id, Desired: true, AddressBookID: book.ID, Href: card.Href, OutgoingBody: card.RemoteBody,
					OutgoingSemanticHash: "pending", LocalHash: storetest.MustPersonSnapshot(t, st, id).Fingerprint,
				})
				require.NoError(t, err)
			}
			if state != "removed" {
				// Before the upgrade ADR was unowned residue.
				saved, err := st.GetVCardResourceEnvelopeContext(ctx, "carddav:1", card.Href)
				require.NoError(t, err)
				adr, err := vcard.NewProperty("", "ADR", ";; Lane ;;;;")
				require.NoError(t, err)
				envelope, err := saved.MergeProperties([]vcard.PropertyEdit{{Property: adr}})
				require.NoError(t, err)
				envelope, err = envelope.PrepareWireRender(saved.RenderMetadata.StoredVersion)
				require.NoError(t, err)
				_, err = st.PutVCardResourceEnvelopeContext(ctx, store.VCardResourceEnvelopeInput{
					PersonID: id, ExpectedRevision: &saved.Revision, Envelope: envelope,
				})
				require.NoError(t, err)
			}
			upgrade := func() {
				t.Helper()
				_, err := st.DB().ExecContext(ctx, `DELETE FROM applied_migrations WHERE name='carddav_addresses'`)
				require.NoError(t, err)
				require.NoError(t, st.InitSchemaContext(ctx))
			}
			before := storetest.MustPersonSnapshot(t, st, id).Profile.Person.Revision
			upgrade()
			after := storetest.MustPersonSnapshot(t, st, id).Profile
			switch state {
			case "conflict", "pending", "removed":
				assert.Empty(t, after.Addresses)
				assert.Equal(t, before, after.Person.Revision)
			case "equal":
				require.Len(t, after.Addresses, 1)
				assert.Equal(t, store.ProvenanceUser, after.Addresses[0].Envelope.Source)
				assert.Equal(t, before, after.Person.Revision)
			default:
				require.Len(t, after.Addresses, 1)
				assert.Equal(t, new(" Lane "), after.Addresses[0].StreetAddress)
				assert.Equal(t, before+1, after.Person.Revision)
				if state == "renamed" {
					assert.Equal(t, new("Local"), after.Person.DisplayName)
				}
			}
			upgrade()
			assert.Equal(t, after, storetest.MustPersonSnapshot(t, st, id).Profile)
			conflicts, err := repo.ListConflicts(ctx, true, carddavrecord.AllAccounts)
			require.NoError(t, err)
			assert.Equal(t, state == "conflict", len(conflicts) > 0)
			if state == "published" || state == "pending" {
				pub, err := repo.GetPublication(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, state == "pending", pub.PendingOperation != "")
			}
			if state == "untouched" || state == "published" {
				card.SemanticHash += "changed"
				conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, book.ID, card.Href, card)
				require.NoError(t, err)
				assert.False(t, conflict)
			}
			if state == "untouched" {
				_, err := st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: book.SyncRevision + 1, RemovedHrefs: []string{card.Href}})
				require.NoError(t, err)
				_, err = st.GetPersonContext(ctx, id)
				assert.ErrorIs(t, err, store.ErrPersonNotFound)
			}
		})
	}
}
