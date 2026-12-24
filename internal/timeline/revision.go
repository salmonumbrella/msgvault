package timeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

// Hash the entry's recorded activity, including which messages a conversation
// entry counts. Anchor selection, open sizes and current contacts or group
// rosters can change independently. Meeting attendees belong to the recorded
// event.
func entryRevision(e Entry) (string, error) {
	e.Anchor, e.Open, e.Revision = false, nil, ""
	if e.Burst != nil {
		e.Burst = new(*e.Burst)
		e.Burst.People = nil
	}
	if e.Message != nil {
		e.Message = new(*e.Message)
		e.Message.People = nil
	}
	if e.Call != nil {
		e.Call = new(*e.Call)
		e.Call.People = nil
	}
	if e.Loop != nil {
		e.Loop = new(*e.Loop)
		e.Loop.Person = Person{}
	}
	data, err := json.Marshal(e, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append(data, e.messageIDs...))
	return hex.EncodeToString(sum[:8]), nil
}

// sectionEntries lists every entry of the view, for updating in place.
func sectionEntries(out *Timeline) []*Entry {
	sections := [][]Entry{out.OpenLoops, out.Upcoming, out.History}
	for _, day := range out.Days {
		sections = append(sections, day.Meetings, day.Bursts, day.Notes)
	}
	var entries []*Entry
	for _, section := range sections {
		for i := range section {
			entries = append(entries, &section[i])
		}
	}
	return entries
}

// linkStandaloneTranscripts gives each standalone transcript entry that offers
// get_meeting_record its whole linked group, so its revision and open size come
// from the same list.
func linkStandaloneTranscripts(ctx context.Context, src Sources, entries []*Entry) error {
	standalone := map[string][]*MeetingEntry{}
	var lookups []store.CalendarOccurrence
	for _, e := range entries {
		opensRecord := slices.ContainsFunc(e.Open, func(o Open) bool { return o.Tool == "get_meeting_record" })
		if !opensRecord || !strings.HasPrefix(e.Ref, "msg:") {
			continue
		}
		if standalone[e.Ref] == nil {
			lookups = append(lookups, store.CalendarOccurrence{Ref: e.Ref})
		}
		standalone[e.Ref] = append(standalone[e.Ref], e.Meeting)
	}
	groups, err := src.Store.ResolveTimelineMeetingsContext(ctx, lookups)
	if err != nil {
		return err
	}
	for ref, meetings := range standalone {
		for _, m := range meetings {
			m.LinkedTranscriptIDs = groups[ref].TranscriptIDs
		}
	}
	return nil
}

func finishEntries(ctx context.Context, src Sources, out *Timeline) error {
	entries := sectionEntries(out)
	if err := linkStandaloneTranscripts(ctx, src, entries); err != nil {
		return err
	}

	// Collect only targets that survived permission filtering. Each distinct
	// ID needs one lookup even when it appears in several sections.
	conversations, messages := map[int64][]*Open{}, map[int64][]*Open{}
	for _, e := range entries {
		revision, err := entryRevision(*e)
		if err != nil {
			return err
		}
		e.Revision = revision
		for j := range e.Open {
			o := &e.Open[j]
			switch o.Tool {
			case "list_messages":
				id, ok := o.Args["conversation_id"].(int64)
				if !ok {
					return fmt.Errorf("timeline: invalid conversation_id for %s", o.Tool)
				}
				conversations[id] = append(conversations[id], o)
			case "get_message":
				id, ok := o.Args["id"].(int64)
				if !ok {
					return fmt.Errorf("timeline: invalid id for %s", o.Tool)
				}
				messages[id] = append(messages[id], o)
			case "get_meeting_record":
				o.Messages = new(int64(len(e.Meeting.LinkedTranscriptIDs)))
			}
		}
	}
	if len(conversations) == 0 && len(messages) == 0 {
		return nil
	}
	counts, sizes, err := src.Store.TimelineOpenSizesContext(ctx, sortedMapKeys(conversations), sortedMapKeys(messages))
	if err != nil {
		return err
	}
	for id, targets := range conversations {
		for _, o := range targets {
			o.Messages = new(counts[id])
		}
	}
	for id, targets := range messages {
		for _, o := range targets {
			o.SizeEstimate = new(sizes[id])
		}
	}
	return nil
}
