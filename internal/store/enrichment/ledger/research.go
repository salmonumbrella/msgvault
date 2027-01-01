package ledger

import "go.kenn.io/msgvault/internal/personfacts"

type PersonResearchFinding struct {
	DecisionKey  string                     `json:"decision_key"`
	TargetKind   personfacts.TargetKind     `json:"target_kind" doc:"attribute or employment"`
	TargetKey    string                     `json:"target_key"`
	Label        string                     `json:"label"`
	Value        string                     `json:"value"`
	Action       personfacts.DecisionAction `json:"action"`
	StillCurrent bool                       `json:"still_current"`
	CitationIDs  []int64                    `json:"citation_ids"`
}
