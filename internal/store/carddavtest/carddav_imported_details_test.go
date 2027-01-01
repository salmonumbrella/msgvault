package carddavtest

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/carddavrecord"
	"go.kenn.io/msgvault/internal/store/carddavrepo"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/carddavfixture"
	"go.kenn.io/msgvault/internal/testutil/enrichmenttest"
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

func TestCardDAVAddressLifeCycle(t *testing.T) {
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
	for _, state := range []string{"untouched", "renamed", "published", "conflict remote", "conflict local", "pending", "lookup only", "removed", "structured name", "equal", "tracked", "corrupt", "named"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			repo := carddavrepo.New(st.Core())
			card := addressCard(book, "ada", "")
			if state == "named" {
				_, err := st.DB().ExecContext(ctx, "INSERT INTO persons (vcard_uid,display_name) VALUES ('ada','Local')")
				require.NoError(t, err)
			}
			if state == "structured name" {
				card.RemoteBody = []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:ada\r\nN:;Ada;;;\r\nEND:VCARD\r\n")
				card.Emails = nil
			}
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			person := carddavfixture.BindingCardPerson(t, st, book, card.Href)
			id := person.ID
			switch state {
			case "tracked":
				e := enrichment.New(st)
				profile := enrichmenttest.Profile(t)
				_, err := e.EnsurePersonEnrichmentProfile(ctx, profile)
				require.NoError(t, err)
				_, _, err = e.GrantPersonEnrichmentConsent(ctx, profile.Fingerprint, "test")
				require.NoError(t, err)
				_, err = st.SetPersonTrackingContext(ctx, id, true)
				require.NoError(t, err)
				_, err = st.DB().ExecContext(ctx, "DELETE FROM person_enrichment_work")
				require.NoError(t, err)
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
			if state != "removed" {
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
			case "lookup only":
				// Preserve the mapped card to exercise the upgrade's subscription filter.
				_, err := st.DB().ExecContext(ctx, st.Rebind(`UPDATE carddav_address_books SET is_subscribed = FALSE,
					is_lookup_source = TRUE, is_write_target = FALSE WHERE id = ?`), book.ID)
				require.NoError(t, err)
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
			if state == "tracked" {
				var queued int
				require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM person_enrichment_work").Scan(&queued))
				assert.Zero(t, queued)
			}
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
			"ADR;GEO=\"geo:1,2\":;;;;;;\r\nEND:VCARD"), 1)
	carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
	id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
	rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
	require.Len(t, rows, 4)
	assert.Nil(t, rows[0].Envelope.VCard.PropID)
	assert.Equal(t, new(";;;;;;;Room 5;;Floor 2"), rows[0].ExtendedComponents)
	assert.Equal(t, new("PT"), rows[0].CountryCode)
	assert.Equal(t, new("US"), rows[1].CountryCode)
	assert.Equal(t, new("CA"), rows[2].CountryCode)
	assert.Equal(t, new("geo:1,2"), rows[3].GeoURI)
}

func TestCardDAVSharedAddress(t *testing.T) {
	for _, n := range []int{2, 3} {
		for _, reverse := range []bool{false, true} {
			for _, action := range []string{"remove book", "remove line", "delete source after publishing", "previously removed"} {
				t.Run(fmt.Sprintf("%d/reverse=%t/%s", n, reverse, action), func(t *testing.T) {
					ctx := t.Context()
					st := testutil.NewTestStore(t)
					discovery := carddavfixture.RoleDiscovery()
					if n == 3 {
						discovery.Books = append(discovery.Books, store.CardDAVDiscoveredBook{
							CanonicalURL: "https://contacts.example/books/alice/third/",
							DisplayName:  "Third", DiscoveryIndex: 2, CanCreate: new(true),
						})
					}
					account, books, err := st.ReplaceCardDAVDiscoveryContext(ctx, discovery)
					require.NoError(t, err)
					if reverse {
						slices.Reverse(books)
					}
					var cards []carddavrecord.RemoteResource
					for i, b := range books {
						require.NoError(t, st.SetCardDAVBookRolesContext(ctx, b.ID, store.CardDAVBookRoles{IsSubscribed: true, IsWriteTarget: i == n-1}, nil))
						street := "Road"
						if action == "delete source after publishing" && i == n-1 {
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
					case "remove book", "previously removed":
						require.NoError(t, st.SetCardDAVBookRolesContext(ctx, books[0].ID, store.CardDAVBookRoles{}, nil))
					case "remove line":
						card := addressCard(books[0], "ada", "")
						card.SemanticHash, card.RemoteETag = "changed", "two"
						carddavfixture.ApplyParticipantBindingCards(t, st, *account, books[0], card)
					default:
						target := publishCardDAVResource(t, st, books[n-1], cards[n-1])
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
						conflict, err := st.CardDAVRemoteUpdateNeedsConflictContext(ctx, books[n-1].ID, target.Href, target)
						require.NoError(t, err)
						assert.False(t, conflict)
					}
					rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
					require.Len(t, rows, 1)
					assert.Equal(t, new("Road"), rows[0].StreetAddress)
					assert.Equal(t, &cards[1].Href, rows[0].Envelope.SourceResourceUID)
				})
			}
		}
	}
}

func TestCardDAVAddressIdentityChange(t *testing.T) {
	for _, state := range []string{"named", "shared"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			st, account, book := storetest.NewCardDAVStore(t)
			if state == "named" {
				_, err := st.DB().ExecContext(ctx, "INSERT INTO persons (vcard_uid,display_name) VALUES ('ada','Local')")
				require.NoError(t, err)
			}
			card := addressCard(book, "ada", "Road")
			carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
			id := carddavfixture.BindingCardPerson(t, st, book, card.Href).ID
			require.Len(t, storetest.MustPersonSnapshot(t, st, id).Profile.Addresses, 1)
			var other string
			if state == "shared" {
				typedAddress(t, st, id)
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
			rows := storetest.MustPersonSnapshot(t, st, id).Profile.Addresses
			if state == "named" {
				assert.Empty(t, rows)
			} else {
				require.Len(t, rows, 2)
				assert.Equal(t, &other, rows[1].Envelope.SourceResourceUID)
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
