package timeline

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	tl.OpenLoops[0].Revision = "0123456789abcdef"
	tl.OpenLoops[0].Open = []Open{{Tool: "list_messages", Messages: new(int64(3000))}}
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
	assert.Equal([]Person{alice}, EntryPeople(Entry{Kind: "call", Call: &CallEntry{People: []Person{alice}}}))
	assert.Equal([]Person{bob}, EntryPeople(Entry{Kind: "loop", Loop: &LoopEntry{Person: bob}}))
	assert.Empty(EntryPeople(Entry{Kind: "note", Note: &NoteEntry{Body: UntrustedText{Text: "Note"}}}))
}

func TestMarkdownEmailCopies(t *testing.T) {
	for _, n := range []int{0, 2} {
		var b strings.Builder
		writeEntry(&b, Entry{Kind: "burst", Burst: &BurstEntry{Channel: "email", Inbound: 2, Outbound: 1, Copies: n}}, time.UTC, false)
		writeEntry(&b, Entry{Kind: "message", Anchor: true, Message: &MessageEntry{Channel: "email", Direction: "inbound", Copies: n}}, time.UTC, false)
		if n == 0 {
			assert.NotContains(t, b.String(), "copies")
			continue
		}
		assert.Contains(t, b.String(), "(↓2 ↑1, 2 copies)")
		assert.Contains(t, b.String(), "[anchor] 00:00 [email inbound, 2 copies]")
	}
}

func TestMarkdownCall(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		seconds int
		detail  string
	}{
		{"answered", 1217, " — 20m17s"},
		{"answered", 9223372037, " — 153722867m17s"},
		{"missed", 0, " — missed"},
		{"unanswered", 0, " — unanswered"},
		{"", 0, ""},
	} {
		e := Entry{Kind: "call", Ref: "msg:12", Time: time.Date(2024, 1, 10, 14, 2, 0, 0, time.UTC), Call: &CallEntry{
			Direction: "inbound", Outcome: tc.outcome, ConnectedSeconds: tc.seconds, People: []Person{{Name: "Alice"}},
		}}
		var b strings.Builder
		writeEntry(&b, e, time.UTC, false)
		assert.Equal(t, "- 14:02 [call inbound] Alice"+tc.detail+" (msg:12)\n", b.String())
	}
}
