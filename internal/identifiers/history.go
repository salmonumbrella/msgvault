package identifiers

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"slices"
	"time"
)

type Observation struct {
	Claim

	MessageID int64     `json:"message_id"`
	Date      time.Time `json:"date"`
}

type Change struct {
	Observation

	decisionKey string
	Previous    []Observation `json:"previous"`
	NearDomain  string        `json:"near_domain,omitempty"`
	Evidence    string        `json:"evidence"`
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

// DecisionKey is durable across review order and time corrections. Version
// the length-delimited encoding independently of the public JSON response.
func (c Change) DecisionKey() string { return c.decisionKey }

func occurrenceKey(identity string, o Observation) string {
	data := fmt.Sprintf("%d:%s:%d:%d:%s:%d:%s", len(identity), identity, o.MessageID, len(o.Kind), o.Kind, len(o.Value), o.Value)
	return fmt.Sprintf("v1:%x", sha256.Sum256([]byte(data)))
}

// Changes carry a short preview. Values holds all supporting IDs once, even
// when the same new claim is repeated for years before review.
const maxPrevious = 8

type baseline struct {
	previous []Observation
	digest   hash.Hash
	domains  []string
}

// Fold consumes observations in date and message order. Each preview includes
// the complete rolling baseline, so stale client approvals fail without
// invalidating a decision that was already made.
func Fold(identity string, observations []Observation, decisions map[string]string) History {
	h := History{Values: []Value{}, Pending: []Change{}}
	first := map[string]int64{}
	known := map[string]*baseline{}
	indices := map[Claim]int{}
	for _, o := range observations {
		if first[o.Kind] == 0 {
			first[o.Kind] = o.MessageID
			known[o.Kind] = &baseline{digest: sha256.New()}
		}
		b := known[o.Kind]
		i, found := indices[o.Claim]
		if !found {
			i = len(h.Values)
			indices[o.Claim] = i
			h.Values = append(h.Values, Value{Claim: o.Claim, FirstSeen: o.Date, Known: first[o.Kind] == o.MessageID})
		}
		v := &h.Values[i]
		v.LastSeen = o.Date
		v.MessageIDs = append(v.MessageIDs, o.MessageID)
		key := occurrenceKey(identity, o)
		if !v.Known {
			switch decisions[key] {
			case "acknowledge":
				v.Known = true
			case "dismiss":
				continue
			default:
				evidence := sha256.Sum256(fmt.Appendf(nil, "preview-v1:%s:%d:%d:%x", key, o.Date.Unix(), o.Date.Nanosecond(), b.digest.Sum(nil)))
				change := Change{Observation: o, Previous: b.previous, decisionKey: key, Evidence: hex.EncodeToString(evidence[:])}
				if o.Kind == "domain" {
					for _, domain := range b.domains {
						if NearDomain(domain, o.Value) {
							change.NearDomain = domain
							break
						}
					}
				}
				h.Pending = append(h.Pending, change)
				continue
			}
		}
		if o.Kind == "domain" && !slices.Contains(b.domains, o.Value) {
			b.domains = append(b.domains, o.Value)
		}
		_, _ = fmt.Fprintf(b.digest, "%s:%d:%d;", key, o.Date.Unix(), o.Date.Nanosecond())
		b.previous = append(b.previous, o)
		if len(b.previous) > maxPrevious {
			b.previous = b.previous[1:]
		}
	}
	// Acknowledgement accepts the value across the counterparty. Dismissal
	// closes only its individual occurrence.
	h.Pending = slices.DeleteFunc(h.Pending, func(c Change) bool { return h.Values[indices[c.Claim]].Known })
	return h
}
