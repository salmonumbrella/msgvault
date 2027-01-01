package carddavtest

import (
	"bytes"
	"slices"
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

func TestCardDAVAddressCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		imported, twoBooks, rename, unsubscribe bool
	}{
		{name: "delete card"},
		{name: "unsubscribe", unsubscribe: true},
		{name: "two books", twoBooks: true},
		{name: "imported", imported: true, twoBooks: true},
		{name: "renamed", imported: true, twoBooks: true, rename: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			books := discoverTwoCardDAVBooks(t, st)
			account, err := carddavrepo.New(st.Core()).GetAccountForBook(ctx, books[0].ID)
			require.NoError(t, err)
			uid := "10000000-0000-4000-8000-000000000001"
			var id int64
			if !tc.imported {
				person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Local"})
				require.NoError(t, err)
				uid, id = person.VCardUID, person.ID
			}
			apply := func(book carddavrecord.AddressBook) carddavrecord.RemoteResource {
				t.Helper()
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: true}, nil))
				card := carddavrecord.RemoteResource{
					Href: book.CanonicalURL + "ada.vcf", RemoteUID: uid, RemoteETag: `"one"`,
					DisplayName: "Ada", SemanticHash: "original",
					RemoteBody: []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:Ada\r\nADR:;;Road;;;;\r\nEND:VCARD\r\n"),
				}
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, book, card)
				return card
			}
			card := apply(books[0])
			person := carddavfixture.BindingCardPerson(t, st, books[0], card.Href)
			if tc.imported {
				id = person.ID
			} else {
				require.Equal(t, id, person.ID)
			}
			profile := func() store.PersonProfile { return storetest.MustPersonSnapshot(t, st, id).Profile }
			before := profile()
			require.Len(t, before.Addresses, 1)
			require.Equal(t, new("Road"), before.Addresses[0].StreetAddress)
			book := books[0]
			if tc.twoBooks {
				book = books[1]
				card = apply(book)
				if tc.rename {
					_, err := st.UpdatePersonDisplayNameContext(ctx, id, before.Person.Revision, new("Local"))
					require.NoError(t, err)
					before = profile()
				}
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, books[0].ID, store.CardDAVBookRoles{}, nil))
				remaining := profile()
				require.Equal(t, before.Person.DisplayName, remaining.Person.DisplayName)
				require.Len(t, remaining.Addresses, 1)
				require.Equal(t, &card.Href, remaining.Addresses[0].Envelope.SourceResourceUID)
			}
			if tc.imported {
				card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("Road"), []byte("Path"), 1)
				card.SemanticHash, card.RemoteETag = "changed", `"two"`
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, book, card)
				updated := profile()
				require.Len(t, updated.Addresses, 1)
				require.Equal(t, new("Path"), updated.Addresses[0].StreetAddress)
			}
			if tc.unsubscribe {
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{}, nil))
			} else {
				_, err := st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: carddavfixture.CurrentBook(t, st, book).SyncRevision, RemovedHrefs: []string{card.Href},
				})
				require.NoError(t, err)
			}
			if tc.imported && !tc.rename {
				_, err := st.GetPersonContext(ctx, id)
				require.ErrorIs(t, err, store.ErrPersonNotFound)
				return
			}
			after := profile()
			assert.Equal(t, new("Local"), after.Person.DisplayName)
			assert.Empty(t, after.Addresses)
			assert.Equal(t, before.Names, after.Names)
			assert.Equal(t, before.ContactPoints, after.ContactPoints)
		})
	}
}

func TestCardDAVAddressLifeCycle(t *testing.T) {
	for _, action := range []string{"change", "remove line", "move", "delete card", "remove book", "ignore book", "account change", "account change shared"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			if action == "account change" {
				_, err := st.DB().ExecContext(ctx, "INSERT INTO persons (vcard_uid,display_name) VALUES ('ada','Local')")
				require.NoError(t, err)
			}
			card := addressCard(book, "ada", "Road")
			apply := func() { t.Helper(); carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card) }
			apply()
			id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
			typed := typedAddress(t, st, id)
			profile := func() store.PersonProfile { return storetest.MustPersonSnapshot(t, st, id).Profile }
			before := profile()
			if action == "account change" {
				require.Equal(t, new("Local"), before.Person.DisplayName)
			}
			require.Len(t, before.Addresses, 2)
			imported := before.Addresses[0]
			require.Equal(t, new("Road"), imported.StreetAddress)
			var other string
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
					SyncRevision: book.SyncRevision + 1, RemovedHrefs: []string{card.Href},
				})
				require.NoError(t, err)
			case "remove book":
				discovery := carddavfixture.RoleDiscovery()
				discovery.Books = discovery.Books[1:]
				_, _, err := st.ReplaceCardDAVDiscoveryContext(ctx, discovery)
				require.NoError(t, err)
			case "ignore book":
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{}, nil))
			case "account change", "account change shared":
				if action == "account change shared" {
					d := carddavfixture.ConcurrentInput("second", "other")
					d.ConnectionName = "other"
					a, books, err := st.ReplaceCardDAVDiscoveryContext(ctx, d)
					require.NoError(t, err)
					require.NoError(t, st.SetCardDAVBookRolesContext(ctx, books[0].ID, store.CardDAVBookRoles{IsSubscribed: true}, nil))
					second := addressCard(books[0], "ada", "Road")
					other = second.Href
					carddavfixture.ApplyParticipantBindingCards(t, st, *a, books[0], second)
				}
				d := carddavfixture.RoleDiscovery()
				d.Username = "new"
				_, _, err := st.ReplaceCardDAVDiscoveryContext(ctx, d)
				require.NoError(t, err)
			}
			after := profile()
			require.Contains(t, after.Addresses, *typed)
			if action == "account change shared" {
				require.Len(t, after.Addresses, 2)
				assert.Equal(t, &other, after.Addresses[1].Envelope.SourceResourceUID)
			} else if action == "move" || action == "change" {
				require.Len(t, after.Addresses, 2)
				for _, row := range after.Addresses {
					if row.Envelope.Source == store.ProvenanceUser {
						continue
					}
					assert.Equal(t, &card.Href, row.Envelope.SourceResourceUID)
					if action == "change" {
						assert.Equal(t, new("Path"), row.StreetAddress)
						assert.NotEqual(t, imported.Envelope.ID, row.Envelope.ID)
						var superseded bool
						require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(
							"SELECT superseded_at IS NOT NULL FROM person_addresses WHERE id = ?"), imported.Envelope.ID).Scan(&superseded))
						assert.True(t, superseded)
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
				if action == "ignore book" || action == "delete card" {
					if action == "ignore book" {
						require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: true}, nil))
					}
					books, err := carddavrepo.New(st.Core()).ListAddressBooks(ctx, carddavrecord.AllAccounts)
					require.NoError(t, err)
					_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
						AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
						SyncRevision: books[0].SyncRevision, ReplaceAll: true, CompletesFullReconcile: true,
						Upserts: []carddavrecord.RemoteResource{card},
					})
					require.NoError(t, err)
					restored := profile()
					require.Len(t, restored.Addresses, 2)
					require.Contains(t, restored.Addresses, *typed)
					assert.Equal(t, new("Road"), restored.Addresses[1].StreetAddress)
					assert.Equal(t, before.ContactPoints, restored.ContactPoints)
					assert.Equal(t, before.Names, restored.Names)
				}
			}
		})
	}
}

func TestCardDAVImportedAddressPublication(t *testing.T) {
	ctx := t.Context()
	st, account, book := storetest.NewCardDAVStore(t)
	card := addressCard(book, "ada", "")
	carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
	id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
	typedAddress(t, st, id)
	card = publishCardDAVResource(t, st, book, card)
	require.Contains(t, string(card.RemoteBody), "Lane")
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("Lane"), []byte("Road"), 1)
	card.SemanticHash, card.RemoteETag = "changed", `"two"`
	conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, book.ID, card.Href, card)
	require.NoError(t, err)
	assert.True(t, conflict)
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
	for _, state := range []string{"untouched", "renamed", "published", "conflict remote", "conflict local", "pending", "lookup only", "removed", "equal", "corrupt"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			repo := carddavrepo.New(st.Core())
			card := addressCard(book, "ada", "")
			if state == "lookup only" {
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsLookupSource: true}, nil))
				card = addressCard(book, "ada", "Lane")
				_, err := st.DB().ExecContext(ctx, "INSERT INTO persons (vcard_uid,display_name) VALUES ('ada','Local')")
				require.NoError(t, err)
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
			}
			var envelope vcard.ResourceEnvelope
			if state != "removed" && state != "lookup only" {
				// Before the upgrade ADR was unowned residue.
				saved, err := st.GetVCardResourceEnvelopeContext(ctx, "carddav:1", card.Href)
				require.NoError(t, err)
				adr, err := vcard.NewProperty("", "ADR", ";; Lane ;;;;")
				require.NoError(t, err)
				envelope, err = saved.MergeProperties([]vcard.PropertyEdit{{Property: adr}})
				require.NoError(t, err)
				envelope, err = envelope.PrepareWireRender(saved.RenderMetadata.StoredVersion)
				require.NoError(t, err)
				_, err = st.PutVCardResourceEnvelopeContext(ctx, store.VCardResourceEnvelopeInput{
					PersonID: id, ExpectedRevision: &saved.Revision, Envelope: envelope,
				})
				require.NoError(t, err)
			}
			switch state {
			case "conflict remote", "conflict local":
				card.RemoteBody = envelope.StoredBody
				carddavfixture.RecordBindingConflict(t, st, book.ID, card, id, addressCard(book, "ada", "Road").RemoteBody)
			case "pending":
				card.RemoteBody = envelope.StoredBody
				metadata, err := vcard.MarshalResourceMetadata(envelope)
				require.NoError(t, err)
				_, err = st.PrepareCardDAVPublicationContext(ctx, store.CardDAVPublicationPlan{
					PersonID: id, Desired: true, AddressBookID: book.ID, Href: card.Href, OutgoingBody: card.RemoteBody,
					OutgoingEnvelopeMetadata: metadata, OutgoingSemanticHash: "pending", LocalHash: storetest.MustPersonSnapshot(t, st, id).Fingerprint,
				})
				require.NoError(t, err)
			case "corrupt":
				_, err := st.DB().ExecContext(ctx, "UPDATE vcard_resource_envelopes SET content_hash='invalid'")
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
			case "conflict remote", "conflict local", "pending", "lookup only", "removed", "corrupt":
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
			require.Equal(t, state == "conflict remote" || state == "conflict local", len(conflicts) > 0)

			switch state {
			case "lookup only":
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: true}, nil))
				_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: book.ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: carddavfixture.CurrentBook(t, st, book).SyncRevision, ReplaceAll: true, CompletesFullReconcile: true,
					Upserts: []carddavrecord.RemoteResource{card},
				})
				require.NoError(t, err)
				rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
				require.Len(t, rows, 1)
				assert.Equal(t, new("Lane"), rows[0].StreetAddress)
			case "conflict remote":
				c := conflicts[0]
				remote := addressCard(book, "ada", "Road")
				remote.RemoteETag, remote.SemanticHash = c.RemoteETag, "remote"
				_, err = st.ResolveCardDAVConflictRemoteContext(ctx, store.CardDAVConflictRemoteResolution{
					ConflictID: c.ID, ExpectedMappingRevision: c.MappingRevision, Remote: remote,
				})
				require.NoError(t, err)
				rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
				require.Len(t, rows, 1)
				assert.Equal(t, new("Road"), rows[0].StreetAddress)
				assert.Equal(t, store.ProvenanceCardDAVImport, rows[0].Envelope.Source)
			case "conflict local":
				c := conflicts[0]
				pending, err := st.PrepareCardDAVConflictLocalContext(ctx, store.CardDAVConflictLocalPlan{
					ConflictID: c.ID, ExpectedMappingRevision: c.MappingRevision, RemoteETag: c.RemoteETag, OutgoingSemanticHash: "local",
				})
				require.NoError(t, err)
				card.RemoteETag, card.SemanticHash = "three", pending.OutgoingSemanticHash
				require.NoError(t, st.CommitCardDAVConflictLocalIntentContext(ctx, store.CardDAVCanonicalMutation{Publication: *pending, Remote: card}))
				assert.Empty(t, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses)
			case "pending":
				pub, err := repo.GetPublication(ctx, id)
				require.NoError(t, err)
				require.NotEmpty(t, pub.PendingOperation)
				card.RemoteETag, card.SemanticHash = "two", pub.OutgoingSemanticHash
				require.NoError(t, st.CommitCardDAVPublicationContext(ctx, store.CardDAVCanonicalMutation{Publication: *pub, Remote: card}))
				assert.Empty(t, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses)
			}
			if state == "published" || state == "pending" {
				pub, err := repo.GetPublication(ctx, id)
				require.NoError(t, err)
				assert.Empty(t, pub.PendingOperation)
			}
			if state == "untouched" || state == "published" || state == "pending" {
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

func TestCardDAVAddressComponents(t *testing.T) {
	st, account, book := storetest.NewCardDAVStore(t)
	card := addressCard(book, "ada", "")
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte(
		"ADR;PROP-ID=1;CC=PT:;;Lane;;;;;Room 5;;Floor 2\r\n"+
			"ADR;PROP-ID=1;CC=US:;;Road;;;;\r\n"+
			"ADR;CC=CA:;;Road;;;;\r\n"+
			"ADR;GEO=\"geo:1,2\":;;;;;;\r\n"+
			"ADR;LABEL=Office:;;;;;;\r\nEND:VCARD"), 1)
	carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
	id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
	rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
	require.Len(t, rows, 5)
	assert.Nil(t, rows[0].Envelope.VCard.PropID)
	assert.Equal(t, new(";;;;;;;Room 5;;Floor 2"), rows[0].ExtendedComponents)
	assert.Equal(t, new("PT"), rows[0].CountryCode)
	assert.Equal(t, new("US"), rows[1].CountryCode)
	assert.Equal(t, new("CA"), rows[2].CountryCode)
	assert.Equal(t, new("geo:1,2"), rows[3].GeoURI)
	assert.Equal(t, new("Office"), rows[4].FreeText)
	assert.Equal(t, ";;;;;;", rows[4].OriginalValue)
}

func TestCardDAVSharedAddress(t *testing.T) {
	for _, action := range []string{"duplicate line", "second book", "subscribe later"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			books := discoverTwoCardDAVBooks(t, st)
			account, err := carddavrepo.New(st.Core()).GetAccountForBook(ctx, books[0].ID)
			require.NoError(t, err)
			person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Local"})
			require.NoError(t, err)
			if action == "duplicate line" {
				books = books[:1]
			}
			var card carddavrecord.RemoteResource
			id := person.ID
			for i, book := range books {
				lookup := i == 1 && action == "subscribe later"
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: !lookup, IsLookupSource: lookup}, nil))
				card = addressCard(book, person.VCardUID, "Road")
				if action == "duplicate line" {
					card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;;Road;;;;\r\nEND:VCARD"), 1)
				}
				if i == 1 && !lookup {
					card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;;Lane;;;;\r\nEND:VCARD"), 1)
				}
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, book, card)
				require.Equal(t, id, carddavfixture.BindingCardPerson(t, st, book, card.Href).ID)
			}
			rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
			require.NotEmpty(t, rows)
			require.Equal(t, new("Road"), rows[0].StreetAddress)
			require.NoError(t, st.SupersedePersonAddressContext(ctx, id, rows[0].Envelope.ID, nil))
			remaining := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
			require.Len(t, remaining, len(rows)-1)

			book := books[len(books)-1]
			if action == "subscribe later" {
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, store.CardDAVBookRoles{IsSubscribed: true}, nil))
			} else {
				card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("TEL:+12025550100\r\nEND:VCARD"), 1)
				card.SemanticHash, card.RemoteETag = "changed", "two"
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, book, card)
			}
			assert.Equal(t, remaining, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses)
		})
	}

	for _, action := range []string{"remove book", "conflict", "remove line", "remove both", "delete source after publishing", "previously removed"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			discovery := carddavfixture.RoleDiscovery()
			discovery.Books = append(discovery.Books, store.CardDAVDiscoveredBook{
				CanonicalURL: "https://contacts.example/books/alice/third/",
				DisplayName:  "Third", DiscoveryIndex: 2, CanCreate: new(true),
			})
			account, books, err := st.ReplaceCardDAVDiscoveryContext(ctx, discovery)
			require.NoError(t, err)
			slices.Reverse(books)
			if action == "conflict" || action == "remove both" {
				books = books[:2]
			}
			var cards []carddavrecord.RemoteResource
			for i, b := range books {
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, b.ID, store.CardDAVBookRoles{IsSubscribed: true, IsWriteTarget: i == len(books)-1}, nil))
				street := "Road"
				if action == "delete source after publishing" && i == len(books)-1 {
					street = ""
				}
				card := addressCard(b, "ada", street)
				if action == "previously removed" {
					card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("ADR:;;Lane;;;;\r\nEND:VCARD"), 1)
				}
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, b, card)
				cards = append(cards, card)
			}
			id := carddavfixture.BindingCardPerson(t, st, books[0], cards[0].Href).ID
			if action == "previously removed" {
				rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
				require.Len(t, rows, 2)
				require.NoError(t, st.SupersedePersonAddressContext(ctx, id, rows[1].Envelope.ID, nil))
			}
			require.Len(t, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses, 1)
			switch action {
			case "conflict":
				remote := bytes.Replace(cards[1].RemoteBody, []byte("END:VCARD"), []byte("TEL:+12025550100\r\nEND:VCARD"), 1)
				carddavfixture.RecordBindingConflict(t, st, books[1].ID, cards[1], id, remote)
				fallthrough
			case "remove book", "previously removed":
				require.NoError(t, st.SetCardDAVBookRolesContext(ctx, books[0].ID, store.CardDAVBookRoles{}, nil))
			case "remove line", "remove both":
				card := addressCard(books[0], "ada", "")
				card.SemanticHash, card.RemoteETag = "changed", "two"
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, books[0], card)
			default:
				target := publishCardDAVResource(t, st, books[len(books)-1], cards[len(books)-1])
				require.Contains(t, string(target.RemoteBody), "Road")
				current, err := carddavrepo.New(st.Core()).ListAddressBooks(ctx, carddavrecord.AllAccounts)
				require.NoError(t, err)
				index := slices.IndexFunc(current, func(b carddavrecord.AddressBook) bool { return b.ID == books[0].ID })
				require.GreaterOrEqual(t, index, 0)
				_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{
					AddressBookID: books[0].ID, ConnectionGeneration: account.ConnectionGeneration,
					SyncRevision: current[index].SyncRevision, RemovedHrefs: []string{cards[0].Href},
				})
				require.NoError(t, err)
				target.RemoteBody = bytes.Replace(target.RemoteBody, []byte("END:VCARD"), []byte("TEL:+15550100\r\nEND:VCARD"), 1)
				target.SemanticHash, target.RemoteETag = "changed", "three"
				conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, books[len(books)-1].ID, target.Href, target)
				require.NoError(t, err)
				// The published line still maps to a retired row from another card.
				assert.True(t, conflict)
			}
			rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
			require.Len(t, rows, 1)
			assert.Equal(t, new("Road"), rows[0].StreetAddress)
			assert.Equal(t, &cards[1].Href, rows[0].Envelope.SourceResourceUID)
			if action == "remove both" {
				card := addressCard(books[1], "ada", "")
				card.SemanticHash, card.RemoteETag = "changed", "two"
				carddavfixture.ApplyParticipantBindingCards(t, st, *account, books[1], card)
				after := storetest.MustPersonSnapshot(t, st, id).Profile
				assert.Empty(t, after.Addresses)
				assert.Len(t, after.Names, 1)
				assert.Len(t, after.ContactPoints, 1)
			}
		})
	}
}

func TestCardDAVAddressGroupLabel(t *testing.T) {
	st, account, book := storetest.NewCardDAVStore(t)
	card := addressCard(book, "ada", "Road")
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("ADR:"), []byte("item1.X-ABLabel:Home\r\nitem1.ADR:"), 1)
	apply := func() store.PersonAddress {
		t.Helper()
		carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
		id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
		rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
		require.Len(t, rows, 1)
		return rows[0]
	}
	first := apply()
	require.Equal(t, new("Home"), first.Label)
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte("NOTE:test\r\nEND:VCARD"), 1)
	card.SemanticHash, card.RemoteETag = "note", "two"
	assert.Equal(t, first.Envelope.ID, apply().Envelope.ID)
	card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("Home"), []byte("Office"), 1)
	card.SemanticHash, card.RemoteETag = "label", "three"
	after := apply()
	assert.Equal(t, new("Office"), after.Label)
	assert.NotEqual(t, first.Envelope.ID, after.Envelope.ID)
}

func TestCardDAVAddressPublishedForm(t *testing.T) {
	for _, field := range []string{"free text", "original", "structured"} {
		t.Run(field, func(t *testing.T) {
			st, account, book := storetest.NewCardDAVStore(t)
			var id int64
			require.NoError(t, st.DB().QueryRowContext(t.Context(), "INSERT INTO persons (vcard_uid,display_name) VALUES ('ada','Local') RETURNING id").Scan(&id))
			input := store.PersonAddressInput{AddressKind: store.PersonAddressPostal, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}}
			line := "ADR;LABEL=Lane:;;;;;;"
			switch field {
			case "free text":
				input.FreeText = new("Lane")
			case "original":
				input.OriginalValue = "Lane"
			case "structured":
				input.OriginalValue = ";;Lane;;;;"
				line = "ADR:;;Lane;;;;"
			}
			row, err := st.AddPersonAddressContext(t.Context(), id, input)
			require.NoError(t, err)
			card := addressCard(book, "ada", "")
			card.RemoteBody = bytes.Replace(card.RemoteBody, []byte("END:VCARD"), []byte(line+"\r\nEND:VCARD"), 1)
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			assert.Equal(t, []store.PersonAddress{*row}, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses)
		})
	}
}
