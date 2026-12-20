package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reviewLocalCard(snap *PersonVCardSnapshot, _ int64) (string, error) {
	return cardDAVBodyHash(snap)
}

func TestCardDAVServeRemovalFloor(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	before, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	first := inferencePerson(t, st, "first@example.com")
	last := inferencePerson(t, st, "last@example.com")
	require.NoError(t, st.ReviewCardDAVExport(ctx, first.ID, true, reviewLocalCard))
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, reviewLocalCard))
	checkpoint, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.DisableCardDAVExport(ctx, id))
	atRemoval, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.ReviewCardDAVExport(ctx, last.ID, true, reviewLocalCard))

	var seen []string
	visit := func(uid, hash string, _ *PersonVCardSnapshot) error {
		assert.NotEmpty(t, hash)
		seen = append(seen, uid)
		return nil
	}
	page, more, err := st.VisitCardDAVChanges(ctx, "device", "", 1, false, visit)
	require.NoError(t, err)
	require.True(t, more)
	require.NotEmpty(t, page)
	require.Equal(t, []string{first.VCardUID}, seen)
	require.NoError(t, st.withTxContext(ctx, func(tx *loggedTx) error { return pruneCardDAVRemovals(ctx, tx, 0) }))
	current, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	// The first page stopped before the removal, but its initial snapshot already excluded it.
	next, more, err := st.VisitCardDAVChanges(ctx, "device", page, 1, false, visit)
	require.NoError(t, err)
	assert.False(t, more)
	assert.Equal(t, current, next)
	for _, expired := range []string{before, checkpoint} {
		_, _, err = st.VisitCardDAVChanges(ctx, "device", expired, 0, false, visit)
		require.ErrorIs(t, err, ErrCardDAVSyncToken)
	}
	assert.Equal(t, []string{first.VCardUID, last.VCardUID}, seen)
	require.NoError(t, st.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		clock, err := readCardDAVClock(ctx, tx, "device")
		if err != nil {
			return err
		}
		_, _, err = clock.decode(clock.token(clock.head+1, 0))
		assert.ErrorIs(t, err, ErrCardDAVSyncToken)
		_, _, err = clock.decode(atRemoval)
		return err
	}))
}

func TestCardDAVServeRollback(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, reviewLocalCard))
	before, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	stop := errors.New("cancel edit")
	err = st.withTxContext(ctx, func(tx *loggedTx) error {
		if err := st.updateCardDAVProjectionsTx(ctx, tx, `UPDATE persons SET display_name='Temporary' WHERE id=?`, id); err != nil {
			return err
		}
		if err := tx.cardDAVChanges.flush(ctx, tx); err != nil {
			return err
		}
		clock, err := readCardDAVClock(ctx, tx, "device")
		if err != nil {
			return err
		}
		position, _, err := clock.decode(before)
		if err != nil {
			return err
		}
		assert.Greater(t, clock.head, position)
		return stop
	})
	require.ErrorIs(t, err, stop)
	after, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestCardDAVServeMembershipPlans(t *testing.T) {
	st := openTestStore(t)
	for _, tc := range []struct {
		name, query string
		args        []any
	}{
		{"edit", fmt.Sprintf(cardDAVCandidatesQuery, "(?)"), []any{"changed"}},
		{"page", cardDAVChangesQuery, []any{1, 0, 256}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := st.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			var steps []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
				steps = append(steps, detail)
			}
			require.NoError(t, rows.Err())
			plan := strings.Join(steps, "\n")
			for _, table := range []string{"p", "e", "i", "c"} {
				assert.Contains(t, plan, "SEARCH "+table+" ")
			}
			assert.Contains(t, plan, "vcard_uid=?")
		})
	}
}

func TestCardDAVServeDirectInferredEdits(t *testing.T) {
	st, id := newPersonFactLedgerStore(t)
	ctx := t.Context()
	env := ValueEnvelopeInput{Source: ProvenanceExtraction}
	_, err := st.AddPersonDateContext(ctx, id, PersonDateInput{DateKind: PersonDateCustom, DateText: new("Private"), Envelope: env})
	require.NoError(t, err)
	_, err = st.AddPersonMediaContext(ctx, id, PersonMediaInput{MediaKind: PersonMediaPhoto, URI: new("relative.jpg"), Envelope: env})
	require.NoError(t, err)
	assert.Zero(t, inferenceRevision(t, st, id))

	category, err := st.AddPersonCategoryContext(ctx, id, PersonCategoryInput{OriginalValue: "Example", Envelope: env})
	require.NoError(t, err)
	assert.Equal(t, int64(1), inferenceRevision(t, st, id))
	require.NoError(t, st.SupersedePersonCategoryContext(ctx, id, category.Envelope.ID, nil))
	assert.Equal(t, int64(2), inferenceRevision(t, st, id))
	date, err := st.AddPersonDateContext(ctx, id, PersonDateInput{DateKind: PersonDateBirthday, Date: PartialDate{Year: new(2001)}, Envelope: env})
	require.NoError(t, err)
	assert.Equal(t, int64(3), inferenceRevision(t, st, id))
	require.NoError(t, st.SupersedePersonDateContext(ctx, id, date.Envelope.ID, nil))
	assert.Equal(t, int64(4), inferenceRevision(t, st, id))
	media, err := st.AddPersonMediaContext(ctx, id, PersonMediaInput{MediaKind: PersonMediaPhoto, Data: []byte("photo"), Envelope: env})
	require.NoError(t, err)
	assert.Equal(t, int64(5), inferenceRevision(t, st, id))
	profile, err := st.GetPersonProfileContext(ctx, id)
	require.NoError(t, err)
	replace := func(data string) {
		t.Helper()
		profile, err = st.ApplyPersonProfilePatchContext(ctx, id, profile.Person.Revision, PersonProfilePatch{
			Media: &PersonMediaPatch{Supersede: []int64{media.Envelope.ID}, Add: []PersonMediaInput{{
				MediaKind: PersonMediaPhoto, Data: []byte(data), Envelope: env,
			}}},
		})
		require.NoError(t, err)
		media = &profile.Media[len(profile.Media)-1]
	}
	replace("photo")
	assert.Equal(t, int64(5), inferenceRevision(t, st, id))
	replace("other")
	assert.Equal(t, int64(6), inferenceRevision(t, st, id))
	require.NoError(t, st.SupersedePersonMediaContext(ctx, id, media.Envelope.ID, nil))
	assert.Equal(t, int64(7), inferenceRevision(t, st, id))
}

func BenchmarkCardDAVServeCatalogEdit(b *testing.B) {
	for _, approved := range []int{0, 10, 100} {
		b.Run(fmt.Sprintf("approved=%d", approved), func(b *testing.B) {
			ctx := b.Context()
			st, err := OpenForTest(ctx, b.TempDir()+"/catalog.db")
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, st.Close()) })
			require.NoError(b, st.InitSchemaContext(ctx))
			for i := range 100 {
				p, err := st.CreateStandalonePersonContext(ctx, PersonCreateInput{Name: fmt.Sprintf("Example %d", i)})
				require.NoError(b, err)
				if i < approved {
					require.NoError(b, st.ReviewCardDAVExport(ctx, p.ID, true, reviewLocalCard))
				}
			}
			def, err := st.CreateAttributeDefinitionContext(ctx, AttributeDefinitionInput{
				ObjectType: AttributeObjectPerson, Slug: "catalog_probe", UniversalID: "test-catalog-probe", VCardProperty: new("X-CATALOG-PROBE"),
				Label: "Probe", ValueType: AttributeValueText, FieldType: AttributeFieldText,
			})
			require.NoError(b, err)
			b.ReportAllocs()
			for b.Loop() {
				def, err = st.UpdateAttributeDefinitionContext(ctx, def.ID, def.Revision, AttributeDefinitionUpdate{IsActive: new(!def.IsActive)})
				require.NoError(b, err)
			}
		})
	}
}
