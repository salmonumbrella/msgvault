package beeper

import (
	"context"
	"time"

	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
)

func (w *AttachmentMirror) imageAnswer(ctx context.Context, d *store.DocbankAttachmentProcessing, p docbankmedia.ProcessingProfile, job docbankmedia.JobStatus, err error) documentProcessingAnswer {
	if err != nil {
		return imageError(err)
	}
	answer := processingJobAnswer(job)
	if answer.outcome == "extracted" {
		if d.TextState == "" || d.TextState == "unavailable" {
			sel := docbankmedia.ProcessingSelector{NodeID: d.NodeID, ContentVersionID: d.VersionID, Profile: w.options.ImageProfile}
			d.TextState, err = w.client.ImageTextState(ctx, sel, d.ContentHash, p.Fingerprint)
		}
		answer = imagePublication(d, job, len(p.EmbeddingBindings), time.Now())
		if err != nil && answer.outcome == "failed:text_unavailable" {
			return documentProcessingAnswer{outcome: "requested", delay: store.BeeperMediaRetryDelay}
		}
	} else if answer.delay == 0 {
		answer.outcome = "failed:" + answer.outcome
	}
	return answer
}

func (w *AttachmentMirror) startImage(ctx context.Context, d store.DocbankAttachmentProcessing, p docbankmedia.ProcessingProfile) (documentProcessingAnswer, string, error) {
	sel := docbankmedia.ProcessingSelector{NodeID: d.NodeID, ContentVersionID: d.VersionID, Profile: w.options.ImageProfile}
	plan, reason, err := w.client.PlanImage(ctx, sel, p)
	if err != nil {
		return imageError(err), "", err
	}
	if reason != "" {
		return documentProcessingAnswer{outcome: reason}, "", nil
	}
	if d.ReviewedPlan != "" && d.ReviewedPlan != plan.Fingerprint {
		return documentProcessingAnswer{outcome: "blocked:plan_changed"}, "", nil
	}
	var visible bool
	err = w.gated(ctx, func() (err error) {
		visible, err = w.store.DocbankImageVisible(ctx, w.destination, sel.Profile, d)
		return err
	})
	if err != nil || !visible {
		return documentProcessingAnswer{retry: true, delay: store.BeeperMediaPollDelay}, "", err
	}
	id, err := w.client.StartProcessing(ctx, sel, plan.Fingerprint)
	if err != nil {
		return imageError(err), "", err
	}
	return processingJobAnswer(docbankmedia.JobStatus{State: "queued"}), id, nil
}

func imageError(err error) documentProcessingAnswer {
	a := processingAnswer(docbankmedia.JobStatus{}, err)
	if a.retry {
		return a
	}
	kind := "failed:"
	if a.blocked {
		kind = "blocked:"
	}
	return documentProcessingAnswer{outcome: kind + docbankmedia.ImageErrorReason(err)}
}

// The rendition waiter can finish before Docbank has created all embedding jobs.
func imagePublication(d *store.DocbankAttachmentProcessing, job docbankmedia.JobStatus, bindings int, now time.Time) documentProcessingAnswer {
	pending := documentProcessingAnswer{outcome: "requested", delay: store.BeeperMediaPollDelay}
	switch {
	case bindings == 0:
		d.EmbeddingState = "unconfigured"
	case job.State == "queued" || job.State == "running" || job.State == "retry_wait":
		d.EmbeddingState = "pending"
		return pending
	case job.State == "completed" && len(job.EmbeddingJobIDs) == bindings && job.CompletedBindings == bindings:
		d.EmbeddingState = "embedded"
	case job.FailureCode != "" || job.State != "completed" && job.State != "partial" || job.State == "partial" && len(job.EmbeddingJobIDs) >= bindings:
		d.EmbeddingState = docbankStateFailed
		return documentProcessingAnswer{outcome: "failed:" + processingCode(job.FailureCode, "embedding_failed")}
	default:
		if d.RecheckUntil == 0 {
			d.RecheckUntil = now.Add(store.BeeperMediaRetryDelay).UnixNano()
		}
		if now.UnixNano() < d.RecheckUntil {
			d.EmbeddingState = "pending"
			return pending
		}
		d.EmbeddingState = "unresolved"
		return documentProcessingAnswer{outcome: "failed:embedding_unresolved"}
	}
	if d.TextState == "unavailable" {
		return documentProcessingAnswer{outcome: "failed:text_unavailable"}
	}
	return documentProcessingAnswer{outcome: "completed"}
}
