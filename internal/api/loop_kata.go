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
	CheckIncomplete bool             `json:"check_incomplete" doc:"msgvault couldn't check every Kata issue, so another may already cite this loop"`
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
	ids       []int64
	input     kataissues.CreateInput
	selectors []kataevidence.Selector
	quotes    []string
}

func (s *Server) loopFiling(ctx context.Context, st loops.Store, id int64, promise bool) (loopFiling, error) {
	f := loopFiling{ids: []int64{id}}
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
			f.quotes = append(f.quotes, textutil.PrefixRunes(p.Quote, kataevidence.MaxChars))
		}
	} else {
		l, ids, err := loops.OpenQuestion(ctx, st, id, now)
		f.ids = ids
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
	filing, openErr := s.loopFiling(ctx, &gatedLoopEvidence{Store: st, gate: s.operationGate}, id, promise)
	if openErr != nil && !errors.Is(openErr, loops.ErrNotOpen) && !errors.Is(openErr, loops.ErrEvidenceIncomplete) {
		writeError(w, http.StatusInternalServerError, "internal_error", "Failed to check the loop")
		return
	}
	// A filed issue is still useful after a reply or a decision closes the loop.
	result, key, incomplete, err := s.kataIssueOperations.Filed(ctx, filing.ids)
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
	evidence, err := ops.Prepare(ctx, f.selectors)
	if err != nil {
		return kataissues.Result{}, err
	}
	if len(evidence) != len(f.selectors) {
		return kataissues.Result{}, kataevidence.ErrUnavailable
	}
	for i, e := range evidence {
		// A sync can edit the message between checking the promise and preparing its citation.
		if len(f.quotes) > 0 && e.Excerpt != f.quotes[i] {
			return kataissues.Result{}, kataevidence.ErrChanged
		}
		f.input.Evidence = append(f.input.Evidence, e.Reference)
	}
	result, err := ops.Create(ctx, key, f.input)
	if errors.Is(err, kataissues.ErrIdempotencyConflict) && result.Issue.UID != "" {
		result.Replayed = true
		return result, nil
	}
	return result, err
}
