package timeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"

	"go.kenn.io/msgvault/internal/remoteimage"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/verification"
)

// Hash the entry's recorded activity. Anchor selection, open sizes and
// current contacts or group rosters can change independently. Meeting
// attendees belong to the recorded event.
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
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8]), nil
}

func finishEntries(ctx context.Context, src Sources, out *Timeline) error {
	sections := [][]Entry{out.OpenLoops, out.Upcoming, out.History}
	for _, day := range out.Days {
		sections = append(sections, day.Meetings, day.Bursts, day.Notes)
	}

	// Collect only targets that survived permission filtering. Each distinct
	// ID needs one lookup even when it appears in several sections.
	conversations, messages := map[int64][]*Open{}, map[int64][]*Open{}
	standalone := map[string][]*Open{}
	var transcripts []store.CalendarOccurrence
	for _, entries := range sections {
		for i := range entries {
			e := &entries[i]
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
					if !strings.HasPrefix(e.Ref, "msg:") {
						o.Messages = new(int64(len(e.Meeting.LinkedTranscriptIDs)))
						continue
					}
					if standalone[e.Ref] == nil {
						transcripts = append(transcripts, store.CalendarOccurrence{Ref: e.Ref})
					}
					standalone[e.Ref] = append(standalone[e.Ref], o)
				}
			}
		}
	}
	groups, err := src.Store.ResolveTimelineMeetingsContext(ctx, transcripts)
	if err != nil {
		return err
	}
	for ref, targets := range standalone {
		for _, o := range targets {
			o.Messages = new(int64(len(groups[ref].TranscriptIDs)))
		}
	}
	if src.MaskMessages != nil && len(messages) > 0 {
		withheld, err := src.MaskMessages(ctx, sortedMapKeys(messages))
		if err != nil {
			return fmt.Errorf("%w: %w", ErrVerificationUnavailable, err)
		}
		for id, masked := range withheld {
			if masked {
				for _, o := range messages[id] {
					o.Bytes = new(int64(len(verification.Masked)))
				}
				delete(messages, id)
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
		body := sizes[id]
		if body.HTML != "" {
			refs, err := src.Store.MessageRemoteImagesContext(ctx, id)
			if err != nil {
				return err
			}
			body.Bytes = int64(len(remoteimage.RewriteHTML(body.HTML, refs)))
		}
		for _, o := range targets {
			o.Bytes = new(body.Bytes)
		}
	}
	return nil
}
