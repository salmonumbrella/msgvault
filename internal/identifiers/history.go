package identifiers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"time"
)

type Observation struct {
	Claim
	MessageID int64     `json:"message_id"`
	Date      time.Time `json:"date"`
}

type Change struct {
	Observation
	Previous   []Observation `json:"previous"`
	NearDomain string        `json:"near_domain,omitempty"`
	Evidence   string        `json:"evidence"`
}

type Value struct {
	Claim
	FirstSeen  time.Time `json:"first_seen"`
	LastSeen   time.Time `json:"last_seen"`
	MessageIDs []int64   `json:"message_ids"`
	Known      bool      `json:"known"`
}

type History struct {
	Values     []Value  `json:"values"`
	Pending    []Change `json:"pending"`
	Incomplete bool     `json:"incomplete"`
}

// Fold processes observations in date and message order. Decisions bind to
// both the current identity and the exact baseline presented for review.
func Fold(identity string, observations []Observation, decisions map[string]string) History {
	h := History{Values: []Value{}, Pending: []Change{}}
	first := map[string]int64{}
	known := map[string][]Observation{}
	indices := map[Claim]int{}
	for _, o := range observations {
		if first[o.Kind] == 0 {
			first[o.Kind] = o.MessageID
		}
		i, found := indices[o.Claim]
		if !found {
			i = len(h.Values)
			indices[o.Claim] = i
			h.Values = append(h.Values, Value{Claim: o.Claim, FirstSeen: o.Date, Known: first[o.Kind] == o.MessageID})
		}
		v := &h.Values[i]
		v.LastSeen = o.Date
		v.MessageIDs = append(v.MessageIDs, o.MessageID)
		if !v.Known {
			change := Change{Observation: o, Previous: known[o.Kind]}
			if o.Kind == "domain" {
				for _, prior := range change.Previous {
					if NearDomain(prior.Value, o.Value) {
						change.NearDomain = prior.Value
						break
					}
				}
			}
			data, _ := json.Marshal([]any{identity, change})
			sum := sha256.Sum256(data)
			change.Evidence = hex.EncodeToString(sum[:])
			switch decisions[change.Evidence] {
			case "acknowledge":
				v.Known = true
			case "dismiss":
			default:
				h.Pending = append(h.Pending, change)
			}
		}
		if v.Known {
			known[o.Kind] = append(known[o.Kind], o)
		}
	}
	return h
}
