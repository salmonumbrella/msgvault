package summaryinfo

import (
	"encoding/json/v2"
	"strconv"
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
	r := ParseRevisions(payload.Summary)
	var parts []PartHistory
	for i := range len(r.Parts) {
		key := strconv.Itoa(i)
		history, edited := r.Edits[key]
		if _, known := r.Parts[key]; !known || r.retracted[i] || !edited || !hasEdit(history) {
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
