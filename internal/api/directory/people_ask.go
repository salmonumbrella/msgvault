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
	op.Description = "Search saved profiles locally, including Notes and How we met. Only the owner can ask. No model is needed. Returns up to 30 people with the matching text marked, the total count and suggestions for narrowing longer lists."
	op.RequestBody = apiwire.JSONRequestBodyFor[AskPeopleRequest](api)
	op.Responses = apiwire.JSONResponsesFor[peopleask.Answer](api, http.StatusOK)
	apiwire.AddErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handleAskPeople))

	op = apiwire.NewOperation("listAskStarters", http.MethodGet, "/people/ask/starters", "Suggest questions about saved people")
	op.Description = "Only the owner can list questions drawn from saved profiles."
	op.Responses = apiwire.JSONResponsesFor[peopleask.StartersResponse](api, http.StatusOK)
	apiwire.AddErrorResponses(api, op.Responses, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handleAskStarters))

	resolve.registerAskHistory(api)
}

func (s *Handler) handleAskPeople(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input AskPeopleRequest
	if !DecodePersonRequest(w, r, &input) {
		return
	}
	question, ok := askQuestion(w, input.Question)
	if !ok {
		return
	}
	s.withAskProfiles(w, r, func(profiles []store.AskProfile, now time.Time) {
		apiwire.WriteJSON(w, http.StatusOK, peopleask.Ask(question, profiles, now))
	})
}

func (s *Handler) handleAskStarters(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.withAskProfiles(w, r, func(profiles []store.AskProfile, now time.Time) {
		apiwire.WriteJSON(w, http.StatusOK, peopleask.StartersResponse{Questions: peopleask.Starters(profiles, now)})
	})
}

func (s *Handler) withAskProfiles(w http.ResponseWriter, r *http.Request, send func([]store.AskProfile, time.Time)) {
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
	send(profiles, now)
}

func askQuestion(w http.ResponseWriter, raw string) (string, bool) {
	question := strings.TrimSpace(raw)
	if question == "" || utf8.RuneCountInString(question) > peopleask.QuestionLimit {
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_question", "Enter a question of up to 500 characters")
		return "", false
	}
	return question, true
}
