package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestLookupPersonPromotion(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	email, err := st.EnsureParticipantContext(ctx, "alex@example.test", "Alex", "example.test")
	require.NoError(t, err)
	phone, err := st.EnsureParticipantByPhone(ctx, "+12025550123", "Alex", "synctech-sms")
	require.NoError(t, err)
	for address, id := range map[string]int64{" Alex@Example.test ": email, "+1 (202) 555-0123": phone} {
		got, err := st.LookupPersonContext(ctx, address)
		require.NoError(t, err)
		require.Equal(t, []store.PersonEmailMatchCandidate{{ParticipantID: id, DisplayName: "Alex"}}, got.Matches)
		p, _, err := st.CreatePersonFromParticipantContext(ctx, got.Matches[0].ParticipantID)
		require.NoError(t, err)
		got, err = st.LookupPersonContext(ctx, address)
		require.NoError(t, err)
		assert.Equal(t, []store.PersonEmailMatchCandidate{{PersonID: p.ID, DisplayName: "Alex"}}, got.Matches)
	}
}

func TestLookupPersonMatches(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	participant := func(email, name string) int64 {
		t.Helper()
		id, err := st.EnsureParticipantContext(ctx, email, name, "example.test")
		require.NoError(t, err)
		return id
	}
	const address = "shared@example.test"
	a := participant("alex@example.test", "Alex")
	p, _, err := st.CreatePersonFromParticipantContext(ctx, a)
	require.NoError(t, err)
	_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressEmail, OriginalValue: address, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	type candidate = store.PersonEmailMatchCandidate
	check := func(value string, want ...candidate) {
		t.Helper()
		got, err := st.LookupPersonContext(ctx, value)
		require.NoError(t, err)
		assert.ElementsMatch(t, want, got.Matches)
	}
	alex := candidate{PersonID: p.ID, DisplayName: "Alex"}
	check(address, alex)
	b := participant(address, "Blair")
	check(address, alex)
	other, _, err := st.CreatePersonFromParticipantContext(ctx, b)
	require.NoError(t, err)
	check(address, alex, candidate{PersonID: other.ID, DisplayName: "Blair"})
	c := participant("casey@example.test", "Casey")
	d := participant("drew@example.test", "Drew")
	_, err = st.AssociateParticipantIdentifierContext(ctx, "email", "Casey@Example.test", d)
	require.NoError(t, err)
	casey := candidate{ParticipantID: c, DisplayName: "Casey"}
	check("casey@example.test", casey, candidate{ParticipantID: d, DisplayName: "Drew"})
	_, err = st.LinkParticipants(c, d)
	require.NoError(t, err)
	check("casey@example.test", casey)
	check("unknown@example.test")
	for _, invalid := range []string{"", "bad", "bad@", "Alex <alex@example.test>"} {
		_, err := st.LookupPersonContext(ctx, invalid)
		assert.ErrorIs(t, err, store.ErrInvalidContactLookup)
	}
}
