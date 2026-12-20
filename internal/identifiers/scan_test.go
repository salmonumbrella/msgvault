package identifiers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdentifierClaims(t *testing.T) {
	claims := Scan("IBAN: GB82 WEST 1234 5698 7654 32\nBIC: deutdeff\nAccount: 00-123\nRouting number: 021000021\nSort code: 00-11-22\nPhone: +1 (415) 555-0100\n> Account: 555\nOrder 111111", `<a href="https://PAY.example.test/aB?ref=X">Pay now</a><blockquote><a href="https://paypal.me/old">Pay</a></blockquote>`)
	assert.ElementsMatch(t, []Claim{{"iban", "GB82WEST12345698765432"}, {"bic", "DEUTDEFF"}, {"account", "00123"}, {"routing", "021000021"}, {"sort_code", "001122"}, {"phone", "+14155550100"}, {"payment_link", "https://pay.example.test/aB?ref=X"}}, claims)
	assert.Equal(t, []Claim{{"reply_to", "new@example.test"}}, ReplyTo([]byte("Reply-To: Vendor <New@Example.test>\r\n\r\n")))
	assert.True(t, NearDomain("example.test", "exampel.test"))
	assert.True(t, NearDomain("example.test", "exarnple.test"))
	assert.False(t, NearDomain("example.test", "different.test"))
}

func TestIdentifierFoldBaselineAndRecurrence(t *testing.T) {
	makeObservation := func(id int64, value string) Observation {
		return Observation{Claim: Claim{Kind: "account", Value: value}, MessageID: id}
	}
	rows := []Observation{makeObservation(1, "001"), makeObservation(1, "002"), makeObservation(2, "002"), makeObservation(3, "003"), makeObservation(4, "003")}
	history := Fold("person:1", rows, nil)
	require.Len(t, history.Pending, 2)
	first := history.Pending[0]
	assert.Len(t, first.Previous, 3)
	acknowledged := map[string]string{first.Evidence: "acknowledge"}
	assert.Empty(t, Fold("person:1", rows, acknowledged).Pending)
	assert.Len(t, Fold("person:2", rows, acknowledged).Pending, 2)
	assert.Len(t, Fold("person:1", rows, map[string]string{first.Evidence: "dismiss"}).Pending, 1)
	rows[0].Value = "004"
	assert.Len(t, Fold("person:1", rows, acknowledged).Pending, 2)
}
