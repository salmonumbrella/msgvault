package summaryinfo

import (
	"encoding/json/v2"
	"sort"
	"strconv"

	"howett.net/plist"
)

// PartHistory contains only recorded events, never an inferred original.
type PartHistory struct {
	Part     int64    `json:"part" doc:"Zero-based Apple message part index"`
	Versions []string `json:"versions,omitempty" doc:"Recorded text in Apple event order"`
	Note     string   `json:"note,omitempty" doc:"Reason this part's history could not be read"`
}

// Decode reads optional detail fields from archived imessage_json. The body
// note is independent of the summary, including when its base64 is invalid.
func Decode(raw []byte) ([]PartHistory, string) {
	var note struct {
		BodyNote string `json:"body_note"`
	}
	if err := json.Unmarshal(raw, &note); err != nil {
		note.BodyNote = ""
	}
	var payload struct {
		Summary []byte `json:"message_summary_info"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, note.BodyNote
	}
	// Ranges are irrelevant to recorded events. Decode them loosely so a bad
	// range cannot hide other parts, while keeping retractions strict.
	var r struct {
		Parts          map[string]any `plist:"otr"`
		Edits          map[string]any `plist:"ec"`
		RetractedParts []int          `plist:"rp"`
	}
	if _, err := plist.Unmarshal(payload.Summary, &r); err != nil {
		return nil, note.BodyNote
	}
	var parts []PartHistory
	indexes := make([]int, 0, len(r.Parts))
	for key := range r.Parts {
		i, err := strconv.Atoi(key)
		if err == nil && i >= 0 && strconv.Itoa(i) == key {
			indexes = append(indexes, i)
		}
	}
	sort.Ints(indexes)
	retracted := make(map[int]bool, len(r.RetractedParts))
	for _, i := range r.RetractedParts {
		retracted[i] = true
	}
	for _, i := range indexes {
		key := strconv.Itoa(i)
		history, edited := r.Edits[key]
		if retracted[i] || !edited || !hasEdit(history) {
			continue
		}
		part := PartHistory{Part: int64(i)}
		events, _ := history.([]any)
		for _, event := range events {
			text, ok := eventText(event)
			if !ok {
				part.Versions = nil
				break
			}
			part.Versions = append(part.Versions, text)
		}
		if len(part.Versions) == 0 {
			part.Note = "Edit history could not be read."
		}
		parts = append(parts, part)
	}
	return parts, note.BodyNote
}
