package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"go.kenn.io/msgvault/internal/identifiers"
	"go.kenn.io/msgvault/internal/sourcescope"
	"go.kenn.io/msgvault/internal/store"
)

type identifierStore interface {
	IdentifierHistoryContext(ctx context.Context, messageID, personID int64, kind string) (identifiers.History, error)
	ReviewIdentifierContext(ctx context.Context, messageID int64, evidence, decision string) error
	BackfillIdentifiersContext(ctx context.Context) (bool, error)
}

type IdentifierReview struct {
	MessageID int64  `json:"message_id"`
	Evidence  string `json:"evidence"`
	Decision  string `json:"decision" enum:"acknowledge,dismiss"`
}

type IdentifierUpdate struct {
	Status string `json:"status"`
	More   bool   `json:"more"`
}

func (s *Server) identifierAccess(r *http.Request) identifierStore {
	if !s.apiRequestAuthorized(r) || s.requestAuthentication(r).Grant != nil || agentReadScoped(r) || sourcescope.IDs(r.Context()) != nil || sourcescope.IncomingRestricted(r.Context()) {
		return nil
	}
	reader, _ := s.store.(identifierStore)
	return reader
}

func (s *Server) identifierChanges(r *http.Request, id int64) ([]identifiers.Change, bool) {
	reader := s.identifierAccess(r)
	if reader == nil {
		return nil, false
	}
	h, err := reader.IdentifierHistoryContext(r.Context(), id, 0, "")
	if err != nil {
		s.logger.Warn("identifier history unavailable", "message_id", id, "error", err)
		return nil, true
	}
	var out []identifiers.Change
	for _, c := range h.Pending {
		if c.MessageID == id {
			out = append(out, c)
		}
	}
	return out, h.Incomplete
}

func (s *Server) handleIdentifierHistory(w http.ResponseWriter, r *http.Request) {
	reader := s.identifierAccess(r)
	if reader == nil {
		writeError(w, 403, "forbidden", "Unrestricted owner access required")
		return
	}
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || len(q["message_id"])+len(q["person_id"]) != 1 || len(q["kind"]) > 1 || q.Has("kind") && !slices.Contains(identifiers.Kinds(), q.Get("kind")) {
		writeError(w, 400, "invalid_request", "Supply exactly one selector and a recognized identifier kind")
		return
	}
	var id, person int64
	var err error
	if q.Has("message_id") {
		id, err = strconv.ParseInt(q.Get("message_id"), 10, 64)
	} else {
		person, err = strconv.ParseInt(q.Get("person_id"), 10, 64)
	}
	if err != nil || id <= 0 && (person <= 0 || q.Get("kind") == "") {
		writeError(w, 400, "invalid_request", "Supply one message ID or a person ID and kind")
		return
	}
	history, err := reader.IdentifierHistoryContext(r.Context(), id, person, q.Get("kind"))
	if err != nil {
		writeError(w, 500, "internal_error", "Cannot read identifier history")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, history)
}

func (s *Server) handleIdentifierUpdate(w http.ResponseWriter, r *http.Request) {
	backend := s.identifierAccess(r)
	if backend == nil {
		writeError(w, 403, "forbidden", "Unrestricted owner access required")
		return
	}
	release, err := s.beginMutation("identifier history")(r.Context())
	if err != nil {
		writeOperationGateBusy(w, r, s.operationGate)
		return
	}
	defer release()
	result := IdentifierUpdate{Status: "ok"}
	if r.URL.Path == "/api/v1/identifiers/review" {
		var req IdentifierReview
		if _, ok := decodeEntityRequestFields(w, r, &req, "identifier review"); !ok {
			return
		}
		if req.MessageID <= 0 || req.Evidence == "" || req.Decision != "acknowledge" && req.Decision != "dismiss" {
			writeError(w, 400, "invalid_request", "Expected a pending identifier and decision")
			return
		}
		err = backend.ReviewIdentifierContext(r.Context(), req.MessageID, req.Evidence, req.Decision)
	} else {
		result.More, err = backend.BackfillIdentifiersContext(r.Context())
	}
	if errors.Is(err, store.ErrStaleIdentifierChange) {
		writeError(w, 409, "conflict", "Refresh identifier history before reviewing")
		return
	}
	if err != nil {
		writeError(w, 500, "internal_error", "Could not update identifier history")
		return
	}
	writeJSON(w, 200, result)
}
