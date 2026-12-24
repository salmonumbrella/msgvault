package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/kataevidence"
	"go.kenn.io/msgvault/internal/kataissues"
	"go.kenn.io/msgvault/internal/loops"
	"go.kenn.io/msgvault/internal/textutil"
)

type FileLoopResponse struct {
	Issue           KataIssueReceipt `json:"issue"`
	AlreadyFiled    bool             `json:"already_filed" doc:"The issue existed before this request"`
	CheckIncomplete bool             `json:"check_incomplete" doc:"msgvault couldn't check every Kata issue, so another may already cite this message"`
}

func registerFileLoop(api huma.API) {
	op := rawAPIV1Operation("fileLoop", http.MethodPost, "/loops/{loop_id}/kata-issue", "File an open loop in Kata or return its existing issue")
	op.Errors = []int{400, 401, 403, 404, 409, 422, 500, 503}
	op.Parameters = []*huma.Param{pathStringParam("loop_id", "A list item's anchor_message_id, or a commitment ID such as c12")}
	op.Responses = jsonResponsesFor[FileLoopResponse](api)
	addActivityErrorResponses(api, op.Responses, op.Errors...)
	registerRawHumaRoute(api, op, withServer((*Server).handleFileLoop))
}

type loopFiling struct {
	turn      []int64
	input     kataissues.CreateInput
	selectors []kataevidence.Selector
}

func (s *Server) loopFiling(ctx context.Context, st loops.Store, id int64, promise bool) (loopFiling, error) {
	f := loopFiling{turn: []int64{id}}
	now, window, err := s.loopTime()
	if err != nil {
		return f, err
	}
	selector := kataevidence.Selector{Kind: "message", MessageID: id}
	var party LoopCounterparty
	var title string
	if promise {
		c, err := loops.OpenCommitment(ctx, st, id, window, now)
		if err != nil {
			return f, err
		}
		party = loopCounterparty(c.Counterparty)
		name := cmp.Or(party.DisplayName, party.Address)
		title = name + " promised"
		if c.Direction == loops.OwedBy {
			title = "Promised " + name
		}
		title += ": " + c.Promises[0].Quote
		for _, p := range c.Promises[:min(len(c.Promises), kataevidence.MaxReferences)] {
			selector.StartRune = new(int(p.Start))
			selector.EndRune = new(int(min(p.End, p.Start+kataevidence.MaxChars)))
			f.selectors = append(f.selectors, selector)
		}
	} else {
		l, turn, err := loops.OpenQuestion(ctx, st, id, now)
		f.turn = turn
		if err != nil {
			return f, err
		}
		party = loopCounterparty(l.Counterparty)
		title = "Reply to "
		if l.Kind == loops.AwaitingReply {
			title = "Waiting on "
		}
		title += cmp.Or(party.DisplayName, party.Address)
		if l.Summary != "" {
			title += ": " + l.Summary
		}
		selector.MaxChars = new(kataevidence.MaxChars)
		f.selectors = []kataevidence.Selector{selector}
	}
	f.input.Title = textutil.TruncateRunes(strings.Join(strings.Fields(title), " "), 512)
	f.input.PersonID = party.PersonID
	return f, nil
}

func (s *Server) handleFileLoop(w http.ResponseWriter, r *http.Request) {
	st, ok := s.loopStore(w)
	if !ok || !s.requireKataIssues(w) {
		return
	}
	id, promise, err := loops.ParseID(r.PathValue("loop_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ctx := r.Context()
	filing, openErr := s.loopFiling(ctx, st, id, promise)
	if openErr != nil && !errors.Is(openErr, loops.ErrNotOpen) && !errors.Is(openErr, loops.ErrEvidenceIncomplete) {
		writeError(w, http.StatusInternalServerError, "internal_error", "Failed to check the loop")
		return
	}
	// A filed issue is still useful after a reply or a decision closes the loop.
	result, key, incomplete, err := s.kataIssueOperations.Filed(ctx, filing.turn, promise)
	switch {
	case errors.Is(err, kataevidence.ErrUnavailable), err == nil && !result.Replayed && errors.Is(openErr, loops.ErrNotOpen):
		writeError(w, http.StatusNotFound, "loop_not_found", "That loop is not open")
		return
	case err != nil:
		s.writeKataIssueError(w, err)
		return
	case !result.Replayed && openErr != nil:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "loop_scan_incomplete", "More history remains. Retry this action to continue checking.")
		return
	case !result.Replayed:
		result, err = filing.create(ctx, s.kataIssueOperations, key)
		if errors.Is(err, kataissues.ErrIssueDeleted) {
			writeError(w, http.StatusConflict, "kata_issue_deleted", "This loop's issue was deleted in Kata, or msgvault can't see it. Restore it in Kata, then file the loop again.")
			return
		}
		if err != nil {
			s.writeKataIssueError(w, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, FileLoopResponse{Issue: kataIssueReceipt(result.Issue), AlreadyFiled: result.Replayed, CheckIncomplete: incomplete})
}

func (f loopFiling) create(ctx context.Context, ops KataIssueOperations, key string) (kataissues.Result, error) {
	evidence, err := f.evidence(ctx, ops)
	if err != nil {
		return kataissues.Result{}, err
	}
	for _, e := range evidence {
		f.input.Evidence = append(f.input.Evidence, e.Reference)
	}
	result, err := ops.Create(ctx, key, f.input)
	if errors.Is(err, kataissues.ErrIdempotencyConflict) && result.Issue.UID != "" {
		result.Replayed = true
		return result, nil
	}
	return result, err
}

// evidence quotes a question message window by window. A promise names exact
// ranges, so its selectors are prepared once.
func (f loopFiling) evidence(ctx context.Context, ops KataIssueOperations) ([]kataevidence.Evidence, error) {
	evidence, err := ops.Prepare(ctx, f.selectors)
	next := f.selectors[0]
	for err == nil && next.MaxChars != nil && len(evidence) < kataevidence.MaxReferences && evidence[len(evidence)-1].NextRune != 0 {
		next.StartRune = new(evidence[len(evidence)-1].NextRune)
		var page []kataevidence.Evidence
		page, err = ops.Prepare(ctx, []kataevidence.Selector{next})
		evidence = append(evidence, page...)
	}
	return evidence, err
}
