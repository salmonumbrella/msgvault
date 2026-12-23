package timeline_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/timeline"
)

func TestBrief(t *testing.T) {
	tl := &timeline.Timeline{Days: []timeline.Day{{Date: "2026-10-19"}, {Date: "2026-10-18"}}}
	long := timeline.UntrustedText{Text: strings.Repeat("界", 240)}
	for range 12 {
		tl.OpenLoops = append(tl.OpenLoops, timeline.Entry{Kind: "loop", Loop: &timeline.LoopEntry{Summary: long}})
		tl.Upcoming = append(tl.Upcoming, timeline.Entry{Kind: "meeting", Meeting: &timeline.MeetingEntry{Title: long}})
		for i := range tl.Days {
			tl.Days[i].Bursts = append(tl.Days[i].Bursts, timeline.Entry{Kind: "burst", AnchorRef: tl.Days[i].Date + "-row", Burst: &timeline.BurstEntry{Snippet: long}})
		}
		tl.CalendarWarnings = append(tl.CalendarWarnings, timeline.CalendarWarning{Ref: "event:1", Reason: long.Text})
	}
	before := timeline.Markdown(tl)
	require.Greater(t, utf8.RuneCountInString(before), 10000)
	got := timeline.Brief(tl)
	assert.LessOrEqual(t, len(got), 6144)
	assert.True(t, utf8.ValidString(got))
	for _, want := range []string{"untrusted", "## Open loops", "## Upcoming", "2026-10-19-row", "2026-10-18-row", "event:1", strings.Repeat("界", 120) + "…"} {
		assert.Contains(t, got, want)
	}
	assert.Equal(t, before, timeline.Markdown(tl))
}

func TestBriefNames(t *testing.T) {
	for name, want := range map[string]string{"+15550100001": "Phone ending 0001", "(555) 010-0001": "Phone ending 0001", "alice@example.com": "Address at example.com", "Alice": "Alice", "Studio 5550100": "Studio 5550100"} {
		p := timeline.Person{Name: name}
		got := timeline.Brief(&timeline.Timeline{OpenLoops: []timeline.Entry{{Kind: "loop", Loop: &timeline.LoopEntry{Person: p}}}, History: []timeline.Entry{{Kind: "message", Message: &timeline.MessageEntry{People: []timeline.Person{p}}}}})
		assert.Equal(t, 2, strings.Count(got, want), name)
		if name != want {
			assert.NotContains(t, got, name)
		}
	}
}
