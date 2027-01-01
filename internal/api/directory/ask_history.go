package directory

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store/askhistory"
	"go.kenn.io/msgvault/internal/store/dbcore"
)

type AskHistoryStore interface {
	Core() dbcore.Core
}

type AskHistoryResponse struct {
	Entries []askhistory.AskHistoryEntry `json:"entries"`
}

type SaveAskHistoryRequest struct {
	Question    string `json:"question"`
	ResultCount *int   `json:"result_count" nullable:"false" minimum:"0"`
}

type PinAskHistoryRequest struct {
	Pinned *bool `json:"pinned" nullable:"false"`
}

func (resolve Routes) registerAskHistory(api huma.API) {
	const path = "/people/ask/history"
	list := apiwire.NewOperation("listAskHistory", http.MethodGet, path, "List saved questions, pinned first")
	list.Responses = apiwire.JSONResponsesFor[AskHistoryResponse](api, http.StatusOK)
	save := apiwire.NewOperation("saveAskHistory", http.MethodPost, path, "Save a question after an answer")
	save.RequestBody = apiwire.JSONRequestBodyFor[SaveAskHistoryRequest](api)
	save.Responses = apiwire.JSONResponsesFor[askhistory.AskHistoryEntry](api, http.StatusOK)
	pin := apiwire.NewOperation("pinAskHistory", http.MethodPatch, path+"/{id}", "Pin or unpin a saved question")
	pin.RequestBody = apiwire.JSONRequestBodyFor[PinAskHistoryRequest](api)
	pin.Responses = apiwire.JSONResponsesFor[askhistory.AskHistoryEntry](api, http.StatusOK)
	remove := apiwire.NewOperation("deleteAskHistory", http.MethodDelete, path+"/{id}", "Delete a saved question")
	remove.Responses = apiwire.RawHumaResponses(http.StatusNoContent)
	clearAll := apiwire.NewOperation("clearAskHistory", http.MethodDelete, path, "Clear all saved questions, including pins")
	clearAll.Responses = apiwire.RawHumaResponses(http.StatusNoContent)
	for _, op := range []*huma.Operation{&pin, &remove} {
		addPositiveInt64PathParameter(op, "id", "Saved question ID")
		apiwire.AddErrorResponses(api, op.Responses, http.StatusNotFound)
	}
	for _, op := range []huma.Operation{list, save, pin, remove, clearAll} {
		apiwire.AddErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
		apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handleAskHistory))
	}
}

func (s *Handler) handleAskHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	st, ok := s.Store.(AskHistoryStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "history_unavailable", "Question history is unavailable")
		return
	}
	history := askhistory.New(st.Core())
	ctx := r.Context()
	var id int64
	if r.PathValue("id") != "" {
		id, ok = personMergePositivePathID(w, r, "id", "invalid_id", "Saved question ID")
		if !ok {
			return
		}
	}
	var result any
	var err error
	switch r.Method {
	case http.MethodGet:
		var entries []askhistory.AskHistoryEntry
		entries, err = history.List(ctx)
		result = AskHistoryResponse{Entries: entries}
	case http.MethodPost:
		var input SaveAskHistoryRequest
		if !DecodePersonRequest(w, r, &input) {
			return
		}
		question, valid := askQuestion(w, input.Question)
		if !valid {
			return
		}
		if input.ResultCount == nil || *input.ResultCount < 0 {
			apiwire.WriteError(w, http.StatusBadRequest, "invalid_result_count", "Enter a non-negative result count")
			return
		}
		result, err = history.Save(ctx, question, *input.ResultCount, s.ClockNow())
	case http.MethodPatch:
		var input PinAskHistoryRequest
		if !DecodePersonRequest(w, r, &input) {
			return
		}
		if input.Pinned == nil {
			apiwire.WriteError(w, http.StatusBadRequest, "invalid_pinned", "Set pinned to true or false")
			return
		}
		result, err = history.Pin(ctx, id, *input.Pinned)
	case http.MethodDelete:
		if id == 0 {
			if r.URL.RawQuery != "" || r.ContentLength != 0 {
				apiwire.WriteError(w, http.StatusBadRequest, "invalid_clear", "To delete one question, put its ID in the path")
				return
			}
			err = history.Clear(ctx)
		} else {
			err = history.Delete(ctx, id)
		}
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		apiwire.WriteError(w, http.StatusNotFound, "question_not_found", "Saved question not found")
	case err != nil:
		s.WriteDirectoryPeopleError(w, err)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		apiwire.WriteJSON(w, http.StatusOK, result)
	}
}
