// Package summaryinfo decodes Apple Messages edits and retractions.
package summaryinfo

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"howett.net/plist"
)

// Revisions stores original UTF-16 ranges and edit histories by decimal part index.
// The rp indexes and lo/le ranges must be plist integers. A summary with
// decimal strings in those fields is ignored.
type Revisions struct {
	Parts map[string]struct {
		Location *int `plist:"lo"`
		Length   *int `plist:"le"`
	} `plist:"otr"`
	// Decode only the latest surviving event so bad history can't hide a retraction.
	Edits          map[string]any `plist:"ec"`
	RetractedParts []int          `plist:"rp"`

	hasEdits  bool
	retracted map[int]bool
}

// ParseRevisions reads the original ranges, edit events and withdrawn part indexes.
func ParseRevisions(blob []byte) Revisions {
	var r Revisions
	if len(blob) == 0 {
		return r
	}
	if _, err := plist.Unmarshal(blob, &r); err != nil || len(r.Parts) == 0 {
		return Revisions{}
	}
	for _, history := range r.Edits {
		if hasEdit(history) {
			r.hasEdits = true
			break
		}
	}
	r.retracted = make(map[int]bool, len(r.RetractedParts))
	for _, i := range r.RetractedParts {
		if _, ok := r.Parts[strconv.Itoa(i)]; ok && i >= 0 && i < len(r.Parts) {
			r.retracted[i] = true
		}
	}
	return r
}

// Only an empty event list confirms that a part has no edits.
func hasEdit(history any) bool {
	events, ok := history.([]any)
	return !ok || len(events) > 0
}

func (r Revisions) Changed() bool {
	return r.hasEdits || len(r.retracted) > 0
}

func (r Revisions) FullyRetracted() bool {
	return len(r.Parts) > 0 && len(r.retracted) == len(r.Parts)
}

// Current rebuilds the plain text column, whose offsets still refer to the
// original message even when a replacement changes the length of a part.
func (r Revisions) Current(original string) (string, bool) {
	units := utf16.Encode([]rune(original))
	// A boundary at a low surrogate would split an encoded rune.
	splitsPair := func(i int) bool {
		return i < len(units) && units[i] >= 0xDC00 && units[i] <= 0xDFFF
	}
	var body strings.Builder
	end := 0
	for i := range len(r.Parts) {
		key := strconv.Itoa(i)
		part := r.Parts[key]
		lo, le := part.Location, part.Length
		valid := lo != nil && le != nil && *lo >= 0 && *le >= 0 && *le <= math.MaxInt-*lo
		// Keep valid withdrawn ranges in the overlap check, even though we skip their text.
		if r.retracted[i] && (!valid || original == "" || *lo+*le > len(units)) {
			continue
		}
		if !valid || *lo < end {
			return "", false
		}
		start := *lo
		end = start + *le
		if r.retracted[i] {
			continue
		}
		if history, edited := r.Edits[key]; edited {
			events, ok := history.([]any)
			if !ok || len(events) == 0 {
				return "", false
			}
			text, decoded := eventText(events[len(events)-1])
			if !decoded {
				return "", false
			}
			body.WriteString(text)
			continue
		}
		if end > len(units) || splitsPair(start) || splitsPair(end) {
			return "", false
		}
		body.WriteString(string(utf16.Decode(units[start:end])))
	}
	return body.String(), true
}

func eventText(value any) (string, bool) {
	event, _ := value.(map[string]any)
	data, _ := event["t"].([]byte)
	return AttributedText(data)
}
