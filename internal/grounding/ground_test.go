package grounding

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGrounded(t *testing.T) {
	for _, tc := range []struct {
		name          string
		kind          Kind
		source, value string
		want          Match
	}{
		{"email amount", Number, "Due $1.2k.", "1200", Match{Unique, 5, 9}},
		{"Beeper grouped", Number, "💬 1,200", "1.2K", Match{Unique, 2, 7}},
		{"Signal millions", Number, "3M", "3,000,000", Match{Unique, 0, 2}},
		{"WhatsApp signed", Number, "€-1,200.50", "-1.2005k", Match{Unique, 1, 10}},
		{"Telegram positive", Number, "+3,000,000", "3m", Match{Unique, 0, 10}},
		{"labeled amount", Number, "Due:1200", "+1.2k", Match{Unique, 4, 8}},
		{"equivalent amounts", Number, "1,200 then 1200.00", "1.2k", Match{Ambiguous, 0, 5}},
		{"iMessage quote", Text, "🙂  ‘Hi’\t\n  Zoe!", " 'Hi'\u00a0Zoe ", Match{Unique, 3, 14}},
		{"Slack overlap", Text, "ééé", "éé", Match{Ambiguous, 0, 2}},
		{"Teams ID", ID, "α007 (007).", "007", Match{Unique, 6, 9}},
		{"meeting date", Date, "On 14 March.", "14 March", Match{Unique, 3, 11}},
		{"timestamp", Date, "2026-03-14T10:00:00Z", "2026-03-14T10:00:00Z", Match{Unique, 0, 20}},
		{"agent transcript", Exact, "🤖 “Hi”  “Hi”", "“Hi”", Match{Ambiguous, 2, 6}},
		{"exact overlap", Exact, "ééé", "éé", Match{Ambiguous, 0, 2}},
		{"spaces stay literal", Exact, "two  spaces", "two spaces", Match{}},
		{"exact whitespace", Exact, "a  b", "  ", Match{Unique, 1, 3}},
		{"blank date", Date, " ", " ", Match{}},
		{"blank ID", ID, "\t\u00a0", "\t\u00a0", Match{}},
		{"literal date spacing", Date, "14  March", "14 March", Match{}},
		{"literal ID spacing", ID, "A  B", "A  B", Match{Unique, 0, 4}},
		{"blank", Text, "some text", " \t", Match{}},
		{"empty", Exact, "some text", "", Match{}},
		{"case", Text, "Move", "move", Match{}},
		{"date format", Date, "2026-03-14", "14 March", Match{}},
		{"partial date", Date, "2026-03-14", "03-14", Match{}},
		{"date in timestamp", Date, "2026-03-14T10:00Z", "2026-03-14", Match{}},
		{"larger day", Date, "114 March", "14 March", Match{}},
		{"leading zeros", ID, "0007", "007", Match{}},
		{"ID case", ID, "Id007", "ID007", Match{}},
		{"compound ID", ID, "case-007", "007", Match{}},
		{"unicode suffix", ID, "007界", "007", Match{}},
		{"precision", Number, "9007199254740993", "9007199254740992", Match{}},
		{"wrong sign", Number, "-1200", "1200", Match{}},
		{"different amount", Number, "900", "1200", Match{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Grounded(tc.source, tc.value, tc.kind))
		})
	}
}

func TestGroundedRejectsNumberFragments(t *testing.T) {
	for _, tc := range []struct{ source, value string }{
		{"11200", "1200"}, {"12000", "1200"}, {"1200.1", "1200"},
		{"1,20,0", "1200"}, {"12,00", "1200"}, {"1,200,00", "1200"},
		{"1.2.00", "1.2"}, {"1200,,123", "1200"}, {"1,,1200", "1200"},
		{"1200e3", "1200"}, {"1.2B", "1.2"}, {"1200b", "1200"}, {"1200kg", "1200"},
		{"A1200", "1200"}, {"1200界", "1200"}, {"ref-1200", "1200"}, {"ref-1200", "-1200"},
		{".1200", "1200"}, {"--1200", "1200"}, {"--1200", "-1200"}, {"-$+1200", "1200"},
		{"-$-€1200", "1200"}, {"-$-€1200", "-1200"},
		{"+-1200", "1200"}, {"+-1200", "-1200"}, {"−1200", "1200"}, {"1200/42", "1200"}, {"1200-42", "1200"},

		// Malformed requested values must not be truncated or coerced either.
		{"0", ""}, {"1200", "1,20,0"}, {"1200", "1200b"}, {"1.2 or 1200", "1.2e3"},
		{"1200", "1200/1"}, {"1200", "++1200"}, {"1200 or -1200", "+-1200"},
	} {
		assert.Equal(t, Match{}, Grounded(tc.source, tc.value, Number), "%q in %q", tc.value, tc.source)
	}
}

func TestGroundedCurrencySigns(t *testing.T) {
	for _, tc := range []struct {
		source, value string
		want          Match
	}{
		{"Refund -$1,200", "-1200", Match{Unique, 7, 14}},
		{"Refund -$1,200", "1200", Match{}},
		{"US$-1,200", "-1200", Match{Unique, 3, 9}},
		{"US$-1,200", "1200", Match{}},
		{"US$-1,200 or -1200", "-1200", Match{Ambiguous, 3, 9}},
		{"Refund -US$1,200", "1200", Match{}},
		{"Refund -US$1,200", "-1200", Match{Unique, 7, 16}},
		{"-US$1,200 or 1200", "1200", Match{Unique, 13, 17}},
		{"-1200", "US$-1,200", Match{Unique, 0, 5}},
		{"-1200", "-US$1,200", Match{Unique, 0, 5}},
		{"Refund -Mex$1,200", "1200", Match{}},
		{"Refund -Mex$1,200", "-1200", Match{Unique, 7, 17}},
		{"-Mex$1,200 or 1200", "1200", Match{Unique, 14, 18}},
		{"-1200", "-Mex$1,200", Match{Unique, 0, 5}},
		{"Mex$-1,200", "-1200", Match{Unique, 4, 10}},
		{"+Mex$1,200", "1200", Match{Unique, 0, 10}},
		{"💳 −€1.2k", "-1,200", Match{Unique, 2, 8}},
		{"−€1.2k", "+1200", Match{}},
		{"+£1,200", "1200", Match{Unique, 0, 7}},
		{"+£1,200", "-1200", Match{}},
		{"-1200", "−€1.2k", Match{Unique, 0, 5}},
		{"1200", "-$1,200", Match{}},
		{"1200", "+£1,200", Match{Unique, 0, 4}},
		{"$-1200", "€−1,200", Match{Unique, 1, 6}},
		{"-$1,200 and +$1200", "1200", Match{Unique, 12, 18}},
		{"-$1,200 and −€1.2k", "-1200", Match{Ambiguous, 0, 7}},
	} {
		assert.Equal(t, tc.want, Grounded(tc.source, tc.value, Number), "%q in %q", tc.value, tc.source)
	}
}

func TestGroundedNonbreakingGroups(t *testing.T) {
	for _, sep := range []string{"\u00a0", "\u202f"} {
		grouped := "1" + sep + "200"
		for _, punctuation := range []string{",", "."} {
			boundary := punctuation + sep
			assert.Equal(t, Match{Ambiguous, 0, 5}, Grounded("1,200"+boundary+"1,200", "1200", Number))
			assert.Equal(t, Match{Ambiguous, 0, 4}, Grounded("1200"+boundary+"1200", "1200", Number))
			list := "1200" + boundary + "900"
			assert.Equal(t, Match{Unique, 0, 4}, Grounded(list, "1200", Number))
			assert.Equal(t, Match{Unique, 6, 9}, Grounded(list, "900", Number))
		}
		assert.Equal(t, Match{Unique, 4, 9}, Grounded("Due "+grouped+" €", "1200", Number))
		assert.Equal(t, Match{Unique, 0, 4}, Grounded("1.2k", grouped, Number))
		assert.Equal(t, Match{Unique, 0, 7}, Grounded("−€"+grouped, "-$1,200", Number))
		assert.Equal(t, Match{Unique, 0, 13}, Grounded("+"+grouped+sep+"000.50", "1200000.5", Number))
		assert.Equal(t, Match{Ambiguous, 0, 5}, Grounded(grouped+" or 1.2k", "1200", Number))
		for _, fragment := range []string{"1", "200", "-200"} {
			assert.Equal(t, Match{}, Grounded(grouped, fragment, Number))
			assert.Equal(t, Match{}, Grounded("-"+grouped, fragment, Number))
		}
		for bad, fragments := range map[string][]string{
			"12" + sep + "00":       {"12", "0", "1200"},
			"1" + sep + ",200":      {"1", "200", "1200"},
			"1" + sep + sep + "200": {"1", "200", "1200"},
			"1,200" + sep + "000":   {"1", "200", "1200", "0", "1200000"},
			"1" + sep + "200,000":   {"1", "200", "200000", "1200", "0", "1200000"},
		} {
			for _, fragment := range fragments {
				assert.Equal(t, Match{}, Grounded(bad, fragment, Number), "%q in %q", fragment, bad)
				assert.Equal(t, Match{}, Grounded(fragment, bad, Number), "%q in %q", bad, fragment)
			}
		}
	}
}

func TestGroundedSpacedCurrency(t *testing.T) {
	for _, gap := range []string{" ", "\t", "\u00a0", "\u202f", "\u2009"} {
		debit := "−€" + gap + "1\u202f200"
		credit := "+" + gap + "$" + gap + "1,200"
		assert.Equal(t, Match{Unique, 2, 10}, Grounded("🙂 "+debit, "-1200", Number))
		assert.Equal(t, Match{}, Grounded(debit, "1200", Number))
		assert.Equal(t, Match{Unique, 0, 5}, Grounded("-1200", debit, Number))
		assert.Equal(t, Match{}, Grounded("1200", debit, Number))
		assert.Equal(t, Match{Ambiguous, 0, 8}, Grounded(debit+" or -1.2k", "-1200", Number))
		assert.Equal(t, Match{Unique, 0, 9}, Grounded(credit, "1200", Number))
		assert.Equal(t, Match{}, Grounded(credit, "-1200", Number))
		assert.Equal(t, Match{Unique, 0, 4}, Grounded("1.2k", credit, Number))
		assert.Equal(t, Match{Unique, 0, 7}, Grounded("-"+gap+"£1200", "-1200", Number))
		for _, tc := range []struct{ sign, value, opposite string }{
			{"−", "-1200", "1200"},
			{"+", "1200", "-1200"},
		} {
			source := "🙂 €" + gap + tc.sign + gap + "1200."
			match := Grounded(source, tc.value, Number)
			require.Equal(t, Match{Unique, 2, 10}, match)
			excerpt := string([]rune(source)[match.Start:match.End])
			assert.Equal(t, Match{Unique, 0, 8}, Grounded(excerpt, tc.value, Number))
			assert.Equal(t, Match{}, Grounded(excerpt, tc.opposite, Number))
		}
	}
	assert.Equal(t, Match{Unique, 0, 8}, Grounded("−€\t1,200", "-1200", Number))
	assert.Equal(t, Match{}, Grounded("−€\t1,200", "1200", Number))
	assert.Equal(t, Match{}, Grounded("−€\n1,200", "-1200", Number))
	assert.Equal(t, Match{}, Grounded("-\t1200", "-1200", Number))
	assert.Equal(t, Match{Unique, 7, 10}, Grounded("-$ 1 2 300", "300", Number))
	assert.Equal(t, Match{}, Grounded("-$ 1 200", "-1200", Number))
	assert.Equal(t, Match{Unique, 4, 8}, Grounded("1 - 1200", "1200", Number))
}
