package timeline

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
)

func TestMarkdownWithEntriesTracksExactLines(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	at := time.Date(2027, 3, 14, 15, 30, 0, 0, time.UTC)
	tl := &Timeline{
		Mode:     ModeDay,
		Timezone: "UTC",
		Window:   Window{From: "2027-03-14", To: "2027-03-15"},
		Now:      at,
		OpenLoops: []Entry{{
			Kind: "loop", Ref: "conv:5", AnchorRef: "msg:50", Time: at,
			Loop: &LoopEntry{
				Kind: "reply_owed", Channel: "email",
				Person:    Person{PersonID: 7, Name: "Alex"},
				OwedSince: at, Summary: UntrustedText{Text: "Need confirmation"},
			},
		}},
		Days: []Day{
			{
				Date: "2027-03-14",
				Bursts: []Entry{{
					Kind: "burst", Ref: "conv:7", AnchorRef: "msg:71", Time: at,
					Burst: &BurstEntry{Channel: "email", Inbound: 1, Snippet: UntrustedText{Text: "First day update"}},
				}},
			},
			{
				Date: "2027-03-15",
				Bursts: []Entry{{
					Kind: "burst", Ref: "conv:7", AnchorRef: "msg:72", Time: at.AddDate(0, 0, 1),
					Burst: &BurstEntry{Channel: "email", Inbound: 2, Snippet: UntrustedText{Text: "Second day update"}},
				}},
			},
		},
	}

	text, entries := MarkdownWithEntries(tl)
	assert.Equal(Markdown(tl), text)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	require.Len(entries, 3)
	assert.Contains(lines[entries[0].Line], "Need confirmation")
	assert.Equal("msg:50", entries[0].Entry.AnchorRef)
	assert.Contains(lines[entries[1].Line], "First day update")
	assert.Equal("msg:71", entries[1].Entry.AnchorRef)
	assert.Contains(lines[entries[2].Line], "Second day update")
	assert.Equal("msg:72", entries[2].Entry.AnchorRef)
	assert.NotEqual(entries[1].Line, entries[2].Line)
}

func TestEntryPeopleExtractsParticipantsAcrossKinds(t *testing.T) {
	assert := assert.New(t)
	alice := Person{PersonID: 1, Name: "Alice"}
	bob := Person{ParticipantID: 2, Name: "Bob"}

	assert.Equal([]Person{alice}, EntryPeople(Entry{Kind: "meeting", Meeting: &MeetingEntry{Attendees: []Person{alice}}}))
	assert.Equal([]Person{bob}, EntryPeople(Entry{Kind: "burst", Burst: &BurstEntry{People: []Person{bob}}}))
	assert.Equal([]Person{alice}, EntryPeople(Entry{Kind: "message", Message: &MessageEntry{People: []Person{alice}}}))
	assert.Equal([]Person{bob}, EntryPeople(Entry{Kind: "loop", Loop: &LoopEntry{Person: bob}}))
	assert.Empty(EntryPeople(Entry{Kind: "note", Note: &NoteEntry{Body: UntrustedText{Text: "Note"}}}))
}

func TestMarkdownPersonHeaderContactFacts(t *testing.T) {
	first := time.Date(2025, 9, 3, 2, 0, 0, 0, time.UTC)
	last := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	monthlyCounts := func(november, october int) []store.TimelineMonthCount {
		counts := make([]store.TimelineMonthCount, 12)
		for i := range counts {
			counts[i].Month = last.AddDate(0, i-11, 0).Format("2006-01")
		}
		counts[0].Count = november
		counts[11].Count = october
		return counts
	}
	header := func(starts *store.TimelineConversationStarts) *PersonHeader {
		return &PersonHeader{
			Address: "alice@example.test", InteractionCount: 57, InferredChannel: "chat",
			FirstContactAt: &first, LastContactAt: &last, CadenceStatus: "ok",
			Channels:           []store.TimelineChannelCount{{Channel: "chat", Count: 40}, {Channel: "email", Count: 17}},
			MonthlyCounts:      monthlyCounts(3, 6),
			ConversationStarts: starts,
		}
	}
	meetings := header(&store.TimelineConversationStarts{})
	meetings.InferredChannel = "meeting"
	meetings.Channels = []store.TimelineChannelCount{{Channel: "meeting", Count: 57}}
	single := &PersonHeader{
		Address: "alice@example.test", InteractionCount: 1, InferredChannel: "email",
		FirstContactAt: &last, LastContactAt: &last,
		Channels:           []store.TimelineChannelCount{{Channel: "email", Count: 1}},
		MonthlyCounts:      monthlyCounts(0, 1),
		ConversationStarts: &store.TimelineConversationStarts{Them: 1},
	}
	const (
		top     = "# Timeline — Relationship (America/Chicago)\n"
		summary = "alice@example.test · 57 interactions · first: 2025-09-02 · last: 2026-10-22 · cadence: ok\n"
		facts   = summary + "Channels: chat 40, email 17\n"
		zeros   = " · 2025-12 0 · 2026-01 0 · 2026-02 0 · 2026-03 0 · 2026-04 0 · 2026-05 0" +
			" · 2026-06 0 · 2026-07 0 · 2026-08 0 · 2026-09 0 · "
		months = "By month: 2025-11 3" + zeros + "2026-10 6\n"
	)
	for _, tc := range []struct {
		name   string
		person *PersonHeader
		want   string
	}{
		{"you", header(&store.TimelineConversationStarts{You: 9, Them: 5}), facts + "You usually start (9 of 14)\n" + months},
		{"they", header(&store.TimelineConversationStarts{You: 5, Them: 9}), facts + "They usually start (9 of 14)\n" + months},
		{"tie", header(&store.TimelineConversationStarts{You: 7, Them: 7}), facts + "You start as often as they do (7 each)\n" + months},
		{"meetings only", meetings, summary + "Channels: meeting 57\n" + months},
		{"one interaction", single, "alice@example.test · 1 interaction · first: 2026-10-22 · last: 2026-10-22\n" +
			"Channels: email 1\nThey usually start (1 of 1)\nBy month: 2025-11 0" + zeros + "2026-10 1\n"},
		{"no contact", &PersonHeader{Address: "alice@example.test"}, "alice@example.test\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Markdown(&Timeline{Mode: ModeRelationship, Timezone: "America/Chicago", Person: tc.person})
			assert.Equal(t, top+tc.want, got)
		})
	}
}
