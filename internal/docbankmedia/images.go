package docbankmedia

import (
	"context"
	"errors"
	"slices"
)

// PlanImage checks the complete profile. Docbank starts all its bindings together.
func (c *Client) PlanImage(ctx context.Context, sel ProcessingSelector, profile ProcessingProfile) (ProcessingPlan, string, error) {
	if !profile.Rendition {
		return ProcessingPlan{}, "skipped:rendition_required", nil
	}
	plan, err := c.PlanProcessing(ctx, sel)
	if err != nil {
		return plan, "", err
	}
	if plan.Selector != sel || plan.ProfileFingerprint != profile.Fingerprint {
		return plan, "blocked:profile_changed", nil
	}
	if reason := plan.RenditionIneligibleReason; reason != "" {
		if !ValidErrorCode(reason) {
			reason = "ineligible"
		}
		return plan, "skipped:" + reason, nil
	}
	bindings, renditions := 0, 0
	for _, hop := range plan.Flow {
		switch hop.Capability {
		case "rendition":
			renditions++
		case "embedding":
			if !slices.Equal(hop.InputClasses, []string{"rendition_chunk"}) {
				return plan, "skipped:non_text_embedding", nil
			}
			bindings++
		case "query_embedding", "reranking":
		default:
			return plan, "blocked:unknown_capability", nil
		}
	}
	if renditions != 1 || bindings != len(profile.EmbeddingBindings) {
		return plan, "blocked:profile_mismatch", nil
	}
	if plan.ConsentRequired || plan.ConsentState != "active" {
		reason := plan.ConsentState
		if !slices.Contains([]string{"revoked", "expired", "required"}, reason) {
			reason = "required"
		}
		return plan, "blocked:consent_" + reason, nil
	}
	return plan, "", nil
}

func ImageErrorReason(err error) string {
	if e, ok := errors.AsType[*HTTPError](err); ok && ValidErrorCode(e.Reason) {
		return e.Reason
	}
	return ErrorCode(err)
}
