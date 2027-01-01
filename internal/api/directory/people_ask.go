package directory

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/peopleask"
	"go.kenn.io/msgvault/internal/store"
)

type AskPeopleStore interface {
	ListAskProfilesContext(ctx context.Context, now time.Time) ([]store.AskProfile, error)
}

type AskPeopleRequest struct {
	Question string `json:"question" doc:"Ask who you know in Lisbon, enter a name, email or phone number, or filter by place:, organization: or category:. Quote phrases to require them."`
}

func (resolve Routes) RegisterAskPeopleRoute(api huma.API) {
	op := apiwire.NewOperation("askPeople", http.MethodPost, "/people/ask", "Ask about saved people")
	op.Description = "Only the owner can ask. Returns up to 30 people, with word matches first. Notes and How we met are searched locally by word only. If no name or full word match answers the question, semantic people search with consent may send the entire question to the embedding provider, including filters from narrowing suggestions. Ask adds no profile text. Only recognized or explicit filters restrict similar results. Quote a phrase to require it and skip semantic search."
	op.RequestBody = apiwire.JSONRequestBodyFor[AskPeopleRequest](api)
	op.Responses = apiwire.JSONResponsesFor[peopleask.Answer](api, http.StatusOK)
	apiwire.AddErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handleAskPeople))
}

func (s *Handler) handleAskPeople(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input AskPeopleRequest
	if !DecodePersonRequest(w, r, &input) {
		return
	}
	question := strings.TrimSpace(input.Question)
	if question == "" || utf8.RuneCountInString(question) > peopleask.QuestionLimit {
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_question", "Enter a question of up to 500 characters")
		return
	}
	st, ok := s.Store.(AskPeopleStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "persons_unavailable", "Saved people are unavailable")
		return
	}
	now := s.ClockNow().UTC()
	profiles, err := st.ListAskProfilesContext(r.Context(), now)
	if err != nil {
		s.WriteDirectoryPeopleError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, peopleask.Ask(question, profiles, now, func(ids []int64, limit int) ([]int64, peopleask.LaneState) {
		return s.AskMeaning(r.Context(), question, ids, limit)
	}))
}
