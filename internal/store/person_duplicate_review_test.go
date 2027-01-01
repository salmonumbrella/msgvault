package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDuplicateReview(t *testing.T) {
	both := map[int64]bool{1: true, 2: true}
	three := map[int64]bool{1: true, 2: true, 3: true}
	for _, tc := range []struct {
		basis              IdentityMatchBasis
		left, right, value string
		holders            map[int64]bool
		tier, reason       string
		warnings           []string
	}{
		{IdentityMatchEmail, "Ada Example", "A. Example", "ada@example.com", both, "very_likely", "Same email address", []string{}},
		{IdentityMatchPhone, "Ada Example", "Ada Example", "", map[int64]bool{1: true, 3: true}, "check_carefully", "Phone not on both people", []string{}},
		{IdentityMatchEmail, "Dr. Ada Example", "Ada Example", "", both, "very_likely", "Same email address", []string{}},
		{IdentityMatchPhone, "प्रिया शर्मा", "रवि शर्मा", "", both, "check_carefully", "Same phone number", []string{"First names differ: प्रिया and रवि"}},
		{IdentityMatchPhone, "Ada Example", "Ben Example", "", three, "check_carefully", "Same phone number", []string{"First names differ: Ada and Ben", "3 people share this phone number"}},
		{IdentityMatchEmail, "Pat Sample Sr.", "Pat Sample Jr", "sample.family@example.com", three, "check_carefully", "Same email address", []string{"One is Jr. and the other Sr.", "3 people share this email address", "A shared inbox"}},
		{IdentityMatchDisplayName, "Éva Test", "Eva Test", "", nil, "likely", "Same name", []string{}},
		{IdentityMatchDisplayName, "Alex Demo", "Alex Sam Demo", "", nil, "likely", "Same name with a middle name added", []string{}},
		{IdentityMatchDisplayName, "Dana Demo", "Danna Demo", "", nil, "check_carefully", "Names spelled nearly the same", []string{}},
		{IdentityMatchStableProviderID, "Dana", "Danna", "", nil, "very_likely", "Same account ID", []string{}},
		{IdentityMatchServiceScopeUsername, "", "", "", nil, "check_carefully", "Same username", []string{}},
		{IdentityMatchConversationMembership, "", "", "", nil, "check_carefully", "Same conversations", []string{}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			c := IdentityMatchCandidate{Basis: tc.basis, LeftID: 1, RightID: 2, LeftKind: IdentityMatchPerson, RightKind: IdentityMatchPerson, NormalizedValue: &tc.value}
			l, r := PersonDuplicateSide{Name: tc.left}, PersonDuplicateSide{Name: tc.right}
			c.annotate(duplicateFacts{PersonDuplicateSide: l}, duplicateFacts{PersonDuplicateSide: r}, tc.holders)
			assert.Equal(t, &PersonDuplicateReview{Tier: tc.tier, Reason: tc.reason, Cautions: tc.warnings, Left: l, Right: r}, c.Review)
		})
	}
	for _, pair := range [][2]string{
		{"प्रिया", "प्रिया"}, {"मीना शर्मा", "मोना शर्मा"},
		{"Mary O’Brien", "Mary Brien"}, {"Jean-Pierre Demo", "Jean Demo"}, {"Sam Smith-Jones", "Sam Jones"},
		{"Alex", "Alex"}, {"123 456", "123 456"}, {"A@example.com", "A@example.com"}, {"Joe Test", "Jon Test"}, {"Dana Test Jr.", "Dana Test Sr."}, {"Dana Test II", "Dana Test"}, {"Dana Q Test", "Dana A Test"},
	} {
		assert.Empty(t, duplicateNameReason(pair[0], pair[1]), pair)
	}
	for _, v := range []string{"No-Reply", "noreply+x", "do-not-reply", "admin", "info+office", "sam_household"} {
		assert.True(t, sharedMailbox(v+"@example.com"), v)
	}
	assert.False(t, sharedMailbox("infante@example.com"))
	assert.False(t, sharedMailbox("pat.noreply@example.com"))
	assert.False(t, sharedMailbox("noreplying@example.com"))
	c := IdentityMatchCandidate{Basis: IdentityMatchDisplayName, LeftKind: IdentityMatchPerson, RightKind: IdentityMatchPerson}
	a := duplicateFacts{PersonDuplicateSide{Name: "Sam Demo"}, "North", "Oslo, Norway"}
	b := duplicateFacts{a.PersonDuplicateSide, "South", "Lisbon"}
	c.annotate(a, b, nil)
	require.Equal(t, "check_carefully", c.Review.Tier)
	assert.Equal(t, []string{"Different organizations and places"}, c.Review.Cautions)
	b.place = "Oslo"
	c.annotate(a, b, nil)
	assert.Equal(t, []string{"Different organizations"}, c.Review.Cautions)
	b.place, b.employer = "Lisbon", "NORTH"
	c.annotate(a, b, nil)
	assert.Equal(t, []string{"Different places"}, c.Review.Cautions)
	c.LeftKind, c.RightKind = IdentityMatchParticipant, IdentityMatchParticipant
	c.annotate(a, a, nil)
	assert.Equal(t, "Similar names", c.Review.Reason)
	assert.Equal(t, "check_carefully", c.Review.Tier)
}
