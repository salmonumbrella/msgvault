package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestLookupPersonMatches(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	st := f.Store
	const address = "shared@example.test"
	a := f.EnsureParticipant("alex@example.test", "Alex", "example.test")
	type candidate = store.PersonEmailMatchCandidate
	check := func(value string, want ...candidate) {
		t.Helper()
		got, err := st.LookupPersonContext(ctx, value)
		require.NoError(t, err)
		assert.ElementsMatch(t, want, got.Matches)
	}
	check(" Alex@Example.test ", candidate{ParticipantID: a, DisplayName: "Alex"})
	phone, err := st.EnsureParticipantByPhone(ctx, "+12025550123", "Alex", "synctech-sms")
	require.NoError(t, err)
	check("+1 (202) 555-0123", candidate{ParticipantID: phone, DisplayName: "Alex"})
	saved, _, err := st.CreatePersonFromParticipantContext(ctx, phone)
	require.NoError(t, err)
	check(" 0012025550123 ", candidate{PersonID: saved.ID, DisplayName: "Alex"})

	p, _, err := st.CreatePersonFromParticipantContext(ctx, a)
	require.NoError(t, err)
	alex := candidate{PersonID: p.ID, DisplayName: "Alex"}
	b := f.EnsureParticipant(address, "Blair", "example.test")
	_, err = st.AssociateParticipantIdentifierContext(ctx, "email", address, a)
	require.NoError(t, err)
	check(address, alex)
	other, _, err := st.CreatePersonFromParticipantContext(ctx, b)
	require.NoError(t, err)
	check(address, alex, candidate{PersonID: other.ID, DisplayName: "Blair"})
	c := f.EnsureParticipant("casey@example.test", "", "example.test")
	d := f.EnsureParticipant("drew@example.test", "Drew", "example.test")
	_, err = st.AssociateParticipantIdentifierContext(ctx, "email", "Casey@Example.test", d)
	require.NoError(t, err)
	casey := candidate{ParticipantID: c}
	check("casey@example.test", casey, candidate{ParticipantID: d, DisplayName: "Drew"})
	_, err = st.LinkParticipants(c, d)
	require.NoError(t, err)
	check("casey@example.test", candidate{ParticipantID: c, DisplayName: "Drew"})
	check("unknown@example.test")
	for _, invalid := range []string{"", "bad", "bad@", "07700 900123", "2025550123", "+1 202 555 0123 ext 4", "+12025550123#4", "+12025550123,4", "+12025550123;4", "+1202555012*3", "Alex <alex@example.test>"} {
		_, err := st.LookupPersonContext(ctx, invalid)
		assert.ErrorIs(t, err, store.ErrInvalidContactLookup)
	}
}
