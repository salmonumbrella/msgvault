package directorytest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonCategoriesAreOneRowPerTagWithHistory(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	personID := storetest.NewPerson(t, st)
	for _, tag := range []string{"Friends", "Book Club"} {
		_, err := st.AddPersonCategoryContext(ctx, personID, store.PersonCategoryInput{
			OriginalValue: tag, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceVCardImport},
		})
		require.NoError(err)
	}
	_, err := st.AddPersonCategoryContext(ctx, personID, store.PersonCategoryInput{
		OriginalValue: "friends", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.ErrorIs(err, store.ErrPersonCategoryDuplicate)
	categories, err := st.ListPersonCategoriesContext(ctx, personID, true)
	require.NoError(err)
	require.Len(categories, 2)
	require.NoError(st.SupersedePersonCategoryContext(ctx, personID, categories[1].Envelope.ID, nil))
	_, err = st.AddPersonCategoryContext(ctx, personID, store.PersonCategoryInput{
		OriginalValue: categories[1].OriginalValue,
		Envelope:      store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(err)
	all, err := st.ListPersonCategoriesContext(ctx, personID, false)
	require.NoError(err)
	assert.Len(all, 3)
}

func TestAddPersonCategoryRejectsBlankValue(t *testing.T) {
	require := require.New(t)
	st := storetest.New(t).Store
	personID := storetest.NewPerson(t, st)
	_, err := st.AddPersonCategoryContext(t.Context(), personID, store.PersonCategoryInput{
		OriginalValue: "   ", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.ErrorIs(err, store.ErrPersonCategoryEmpty)
}

func TestPersonCategoryCatalog(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	f := storetest.New(t)
	st := f.Store
	alice, bob := storetest.MustTwoPersonIDs(t, f)
	add := func(id int64, value string) {
		t.Helper()
		_, err := st.AddPersonCategoryContext(ctx, id, store.PersonCategoryInput{
			OriginalValue: value,
			Envelope: store.ValueEnvelopeInput{
				Source: store.ProvenanceUser, SourceRef: new("card-1"),
				Pref: new(2), TypeTokens: []string{"work"},
			},
		})
		require.NoError(err)
	}
	add(alice, " angel ")
	add(bob, "Angel")
	add(bob, "Investor")
	tags, err := st.ListPersonCategorySummariesContext(ctx)
	require.NoError(err)
	assert.Equal([]store.PersonCategorySummary{
		{Value: "angel", PersonCount: 2}, {Value: "Investor", PersonCount: 1},
	}, tags)

	profile := func(id int64) *store.PersonProfile {
		t.Helper()
		p, err := st.GetPersonProfileContext(ctx, id)
		require.NoError(err)
		return p
	}
	a, b := profile(alice), profile(bob)
	_, err = st.RenamePersonCategoryContext(ctx, "angel", "")
	require.ErrorIs(err, store.ErrPersonCategoryEmpty)
	for _, to := range []string{"bad\rtag", "bad\x00tag"} {
		_, err := st.RenamePersonCategoryContext(ctx, "angel", to)
		require.ErrorIs(err, store.ErrInvalidPersonCategoryText)
		assert.Equal(a, profile(alice))
		assert.Equal(b, profile(bob))
	}
	n, err := st.RenamePersonCategoryContext(ctx, " aNgEl ", " investor ")
	require.NoError(err)
	assert.Equal(int64(2), n)
	for _, before := range []*store.PersonProfile{a, b} {
		after := profile(before.Person.ID)
		assert.Equal(before.Person.Revision+1, after.Person.Revision)
		require.Len(after.Categories, 1)
		if before == a {
			assert.Equal("investor", after.Categories[0].OriginalValue)
		} else {
			assert.Equal(b.Categories[1], after.Categories[0])
		}
	}

	n, err = st.RenamePersonCategoryContext(ctx, "investor", "Investor")
	require.NoError(err)
	assert.Equal(int64(1), n)
	current := profile(alice)
	require.Len(current.Categories, 1)
	assert.Equal("Investor", current.Categories[0].OriginalValue)
	env := current.Categories[0].Envelope
	assert.Equal(new(2), env.Pref)
	assert.Equal([]string{"work"}, env.TypeTokens)
	assert.Equal(new("card-1"), env.SourceRef)
	assert.Equal(b.Person.Revision+1, profile(bob).Person.Revision)

	n, err = st.DeletePersonCategoryContext(ctx, " INVESTOR ")
	require.NoError(err)
	assert.Equal(int64(2), n)
	assert.Empty(profile(alice).Categories)
	assert.Empty(profile(bob).Categories)
	tags, err = st.ListPersonCategorySummariesContext(ctx)
	require.NoError(err)
	assert.Equal([]store.PersonCategorySummary{}, tags)
	history, err := st.ListPersonCategoriesContext(ctx, alice, false)
	require.NoError(err)
	require.Len(history, 3)
	for _, tag := range history {
		assert.NotNil(tag.Envelope.SupersededAt)
	}
}
