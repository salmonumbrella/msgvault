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
	assert.Empty(t, Scan("I changed my order number to 447700900123", ""))
}

func TestIdentifierAlternatives(t *testing.T) {
	assert.ElementsMatch(t, []Claim{{"account", "123"}, {"account", "456"}, {"bic", "DEUTDEFF"}},
		Scan("Account: 123\n> Account: 789", "<p>Account: 123</p><p>Account: 456</p><p>BIC: deutdeff</p><blockquote>Account: 999</blockquote>"))
}

func TestIdentifierFoldBaselineAndRecurrence(t *testing.T) {
	makeObservation := func(id int64, value string) Observation {
		return Observation{Kind: "account", Value: value, MessageID: id}
	}
	rows := []Observation{makeObservation(1, "001"), makeObservation(1, "002"), makeObservation(2, "002"), makeObservation(3, "003"), makeObservation(4, "003")}
	history := Fold("person:1", rows, nil)
	require.Len(t, history.Pending, 2)
	first := history.Pending[0]
	assert.Len(t, first.Previous, 3)
	assert.Equal(t, "v1:f33065af393b2e76474b1222fc3704c61900721788b3d8782d77956686157f14", first.DecisionKey())
	acknowledged := map[string]string{first.DecisionKey(): "acknowledge"}
	assert.Empty(t, Fold("person:1", rows, acknowledged).Pending)
	assert.Len(t, Fold("person:2", rows, acknowledged).Pending, 2)
	assert.Len(t, Fold("person:1", rows, map[string]string{first.DecisionKey(): "dismiss"}).Pending, 1)
	rows[0].Value = "004"
	updated := Fold("person:1", rows, nil)
	require.Len(t, updated.Pending, 2)
	assert.NotEqual(t, first.Evidence, updated.Pending[0].Evidence)
	assert.Empty(t, Fold("person:1", rows, acknowledged).Pending)
}

func TestIdentifierDraftUsesIncomingNormalization(t *testing.T) {
	for _, tc := range []struct{ claim, bare, kind, want string }{
		{"Phone: +4420712345", "Use +4420712345", "phone", "+4420712345"},
		{"SWIFT: DEUTDEFF", "deutdeff", "bic", "DEUTDEFF"},
		{"Pay: https://Pay.Example.test/AbC?ref=123", "https://pay.example.test/AbC?ref=123.", "payment_link", "https://pay.example.test/AbC?ref=123"},
		{"https://paypal.me/Shop/22", "https://paypal.me/Shop/30?ref=2", "payment_link", "https://paypal.me/Shop"},
		{"https://buy.stripe.com/Shop?utm_id=123", "https://buy.stripe.com/Shop?utm_id=789", "payment_link", "https://buy.stripe.com/Shop"},
	} {
		want := Claim{tc.kind, tc.want}
		assert.Contains(t, Scan(tc.claim, ""), want)
		candidates, _ := DraftProbe{Body: tc.bare}.Candidates()
		assert.Contains(t, candidates, want)
	}
	assert.Empty(t, Scan("Pay: https://checkout.stripe.com/c/pay/cs_session1", ""))
}

func largeHistory() []Observation {
	rows := make([]Observation, 10000)
	for i := range rows {
		v := "001"
		if i >= 5000 {
			v = "002"
		}
		rows[i] = Observation{MessageID: int64(i + 1), Claim: Claim{"account", v}}
	}
	return rows
}

func TestIdentifierBoundedEvidence(t *testing.T) {
	var rows []Observation
	for _, id := range []int64{1, 3, 4, 5, 6, 7, 8, 9, 10} {
		rows = append(rows, Observation{MessageID: id, Kind: "account", Value: "001"})
	}
	for _, id := range []int64{11, 12} {
		rows = append(rows, Observation{MessageID: id, Kind: "account", Value: "002"})
	}
	history := Fold("person:1", rows, nil)
	require.Len(t, history.Pending, 2)
	assert.Len(t, history.Values[0].MessageIDs, 9)
	last := history.Pending[1]
	assert.Equal(t, rows[1:9], last.Previous)
	assert.Empty(t, Fold("person:1", rows, map[string]string{last.DecisionKey(): "acknowledge"}).Pending)
	rows[0].MessageID = 2
	updated := Fold("person:1", rows, nil)
	require.Len(t, updated.Pending, 2)
	assert.Equal(t, last.Previous, updated.Pending[1].Previous)
	assert.NotEqual(t, last.Evidence, updated.Pending[1].Evidence)
}

func BenchmarkIdentifierRepeatedChanges(b *testing.B) {
	rows := largeHistory()
	for b.Loop() {
		Fold("person:1", rows, nil)
	}
}
